# WebKVM — Contexto para desarrollo (AGENTS)

> Documento vivo para agentes y humanos.
> Rama `main`; release en preparación, `v0.1.24` (2026-12-26); última publicada, `v0.1.23-fix01`.

## 1. Qué es

WebKVM convierte cualquier Linux (Ubuntu/Debian/Fedora/Arch/Alma/Rocky) en nube privada en 1 min, sin reinstalar.
Binario único Go ~14 MB, ~15 MB RAM en idle. Gestiona **QEMU/KVM + Incus/LXC** bajo un solo dashboard.

- Web UI: Svelte 5 (runes) + Tailwind v4 + xterm WebGL + noVNC, servida **embebida** en el binario.
- Server: Go 1.26 + CGO libvirt + chi + JWT + WebSocket + SSE.
- CLI: `webkvm-cli` (Go puro, sin CGO), zero-token como root.
- Instalación: `scripts/install-webkvm.sh` → `packaging/standalone/install.sh` (nativo systemd) o Docker (`docker-compose.yml`).
- Docs usuario en `docs/` (cada `.md` tiene espejo `.es.md`). No duplicar aquí guías de uso; esto es contexto técnico.

## 2. Mapa del repo

```
webkvm/
  backend/           Go (module webkvm, go 1.26.12). unos 970 .go, ~246k líneas (~148k sin tests)
    cmd/server/      main.go (1123L) + tls.go — único binario prod
    cmd/cli/         main.go (2007L) — webkvm-cli
    cmd/migrate-disk-names/  one-shot renombrado discos
    internal/        50 paquetes (ver §3)
    internal/frontend/dist/  copia de ../frontend/dist (la hace make, no editar a mano)
  frontend/          Svelte 5 + Vite 6. Unos 410 ficheros en src/ (224 .svelte)
    src/routes/      22 rutas hash `#/...` (VmList, VmDetail, VmCreate, MultiView, Storage, Networks, Backup, Firewall, ...)
    src/lib/components/vm-detail/  16 submódulos (overview/hardware/disks/net/usb/pci/console/metrics/...)
    src/lib/stores/  15 stores .svelte.js (auth, events, tasks, theme, terminalSettings, ...)
    src/lib/utils/   18 helpers + 18 *.test.js
    src/lib/i18n.svelte.js  11k líneas, locales en/es/ca
    dist/            salida vite (no editar; la regenera make)
  scripts/           instaladores y utilidades (ver §5)
  packaging/         standalone/ (install/update/uninstall canónicos), nfpm deb/rpm, arch PKGBUILD, docker/
  docs/ + docs/runbooks/  guías usuario y runbooks ops
  Dockerfile, docker-compose.yml, docker-entrypoint.sh
  Makefile (SHELL=bash, VERSION sin `v`), install.sh, .env.example
  .github/workflows/  ci.yml, release.yml, docker-publish.yml
```

## 3. Backend (Go)

### 3.1 Entradas

- `backend/cmd/server/main.go`: carga `config.Load` + `configstore`, TLS (`tls.go`: off/selfsigned/letsencrypt), abre libvirt, `EnsureDefaults + CleanupStaleImports`, inyecta todo en `api.NewRouter(...)` (sin globales salvo `libvirt.SetNetStore/SetNATChecker`, `compute.BindHelpers`). HTTP: 30s header / 30m write / 120s idle + `LimitListener` + `Cooldown`. Shutdown ordenado con `FlushAndWait()` y `hub.Close()` antes.
- `backend/cmd/cli/main.go`: `--server/--token/--insecure/--json`, `login/logout`, zero-token local firmando HS256 con `/opt/webkvm/jwt.key` como admin. Subcomandos: `vms/images/storage/disks/networks/settings/audit/users/tokens/backup/snippets`.
- `backend/internal/frontend/embed.go`: `//go:embed all:dist`. El frontend se sirve desde aquí.

### 3.2 Paquetes `internal/` (50)

`api appliances audit auth backupcrypt backupfiles backupstore cloudinit compute (compute/incus) config configstore diskprobe diskstate events firewall frontend fsutil ha hainstall helperscripts hostcaps hostsched imgsafe incusremote libvirt libvirtbackup logging mdraid metrics models netfile netguard netprofiles netstore nodes notify oidc pve remotebrowse safego smart sysutil teams tokens user vmsched volumes vzdump webpush zvol`

Ficheros grandes (orientación, no editar monolitos sin descomponer):
`compute/incus/incus.go:4220 backupstore/runner.go:2727 api/vms.go:2208 api/storage.go:2003 api/console.go:1535 api/host_disks.go:1528 models/types.go:1500 libvirt/domain.go:1395 libvirt/storage.go:1383`

### 3.3 Módulos clave

- **Libvirt/KVM** `internal/libvirt/`: `domain.go` + `domain_{xml,lifecycle,devices,snapshots,pci,usb,shares,policy,export_import}.go`, `storage.go`, `network.go`, `guestagent.go`, `ova.go`, `secret.go`, `metrics.go`, etc.
- **Compute seam** `internal/compute/`: `backend.go:533` interfaz `Backend` (~80 métodos). `kvm.go` adaptador delgado, `combined.go` KVM+Incus. Handlers **nunca** importan libvirt directo: van vía `compute.Backend`.
- **Auth** `internal/auth/`: `jwt.go` (Manager, Claims epoch/jti/mcp, CSRF double-submit), `rbac.go`, `ticket.go` (ticket `?ticket=` 30s un solo uso para serial/host-PTY/SSE), `vnc_ticket.go` (`?vt=` 1h reutilizable acotado a VM), `cookie/ratelimit/blacklist/totp/webauthn/must_change.go`.
- **API** `internal/api/`: `router.go:788` (chi + Recoverer/securityHeaders/requestLogger/limitBody/cors/JWT/rateLimit/SessionEnforcer), `handler.go` (todo inyectado + `deployLock` por nombre VM), `vms/storage/console/console_serial/events/networks/firewall/cloudinit/backup/host_*.go`, `middleware_*.go`, `authz.go`, `capability_gate`.
- **WS/PTY**: `gorilla/websocket` en `console.go` (VNC/SPICE binario, ping 25s), `console_serial.go` (`creack/pty`, single-flight por VM, timeout inactividad).
- **SSE** `internal/events/hub.go:146` (buffer 16, drop slow clients). Origen: `libvirt.StartEventLoop` + `MetricsCollector.SetSink`. Frontend: `events.svelte.js` con backoff 1s→30s.
- **Storage/Red**: vía `compute.Backend` → libvirt; más `zvol/`, `diskprobe/`, `diskstate/`, `netstore/`, `remotebrowse/` (SMB/NFS).
- **Transversales**: `backupstore/` (store/runner/producer/retention/s3/sftp/chain), `metrics/` (history/grafana/prometheus/alerts), `notify/`, `nodes/registry.go`, `audit/audit.go`, `config/` + `configstore/` (hot-reload), `netguard/` (jail/limitlistener/cooldown/ssh_watcher), `vmsched/` (cron), `vzdump/`, `appliances/`, `models/types.go:1500`.

### 3.4 Patrones obligatorios

1. **`sysutil.CommandRunner`** (`sysutil/runner.go:9`): `OSCommandRunner` en prod, `MockCommandRunner` en tests. Todo `exec` nuevo **debe** usarlo (inyectado). Ref: `smart/smart.go`, `mdraid/`, `zvol/`, `hostcaps/`.
2. **`context`**: `exec.CommandContext`, `RunWithTimeout`, timeout 15s en virsh guest-agent. Nada de `time.Sleep` rígido en backend: usar `<-ctx.Done()` / canales.
3. **Tickets, no JWT en URL**: JWT solo en cookie HttpOnly o `Authorization: Bearer`. En URLs solo `?ticket=` (30s/1 uso) o `?vt=` (consola). Validar scope por path (`ticketAllowedPath` / `vncTicketAllowedPath`).
4. **Seam `compute.Backend`**: handlers contra interfaz, no contra libvirt.
5. **Sin `panic()` en prod**: devolver error + defaults seguros (`internal/cloudinit`, `internal/user` ya saneados).
6. **Seguridad storage/imágenes**: `backing_guard`, `imgsafe`, `confine/path_safety`, pools fail-closed, dialer anti-SSRF (bloquea 10/8, 172.16/12, 192.168/16, 127/8, 169.254/16, 100.64/10, fc00::/7...), firewall con ventana de confirmación 30s + rollback.
7. **Tests**: unos 580 `*_test.go`. Convención: unit con mocks (`CommandRunner`, stores temp), sin integración real. Cobertura fuerte en auth/RBAC, XML libvirt, storage/backup, red/firewall, métricas.

## 4. Frontend (Svelte 5)

- Router hash en `src/lib/router.svelte.js:40-69`. Rutas: `vms`, `vms/new`, `vms/:id`, `apps/images/multiview/storage/media/networks/backup/firewall/audit/users/nodes/snapshots/status/host-console/settings/account`, `login`.
- `src/App.svelte`: lazy `routeLoaders`, ciclo SSE (`events.svelte.js`), RBAC, `HostConsole` persistente.
- `routes/VmDetail.svelte` (~2500L, orquestador con tabs) + `lib/components/vm-detail/` (16 piezas). No re-monolitizar.
- `TerminalPanel.svelte:830`: xterm + Fit/Webgl(fallback DOM)/Unicode11/WebLinks/Clipboard. `mode=vm` → `/api/vms/{id}/serial?ticket=`, `mode=host` → `/api/host/terminal?ticket=`. Temas en `utils/terminalConfig.js`, prefs en `stores/terminalSettings.svelte.js` (`webkvm.term.*`).
- `routes/MultiView.svelte`: video-wall noVNC vía `iframe /console/{id}?vt=&embedded=1`, grid 1-4 cols, `postMessage` broadcast, persistencia `webkvm.multiview.*`.
- `stores/tasks.svelte.js` + `TaskDrawer.svelte` + `TaskCenter.svelte`: drawer `Ctrl+J`, altura 160-600px (`webkvm.taskdrawer.height.v1`), split lista+logs.
- `stores/events.svelte.js`: `EventSource /api/events` (cookie, sin ticket), backoff 1s→30s. Un solo punto de consolidación SSE: no crear más `setInterval` de polling.
- i18n `src/lib/i18n.svelte.js`: `t(key,vars)`, locales `en/es/ca`, persistencia `webkvm.locale`. **Toda string visible debe tener clave en los 3 idiomas.** Verificar con `scripts/check-i18n.sh`.
- Componentes capitalizados deben estar importados (verifica `scripts/check-undefined-components.sh`).
- Build: `vite build` → `frontend/dist/` (`manualChunks`: vendor-xterm/novnc/lucide/ui/cron/qr, app, i18n). `make build-backend` copia a `backend/internal/frontend/dist/` y compila con CGO. Dev sin embed: `make dev-backend` (go run :8080) + `make dev-frontend` (vite :5173 con proxy a 8080).
- Tests: `npm test` (26 node puros `src/lib/**/*.test.js`) y `npm run test:dom` (7 happy-dom `*.dom.test.js`). Config en `vite.config.js` / `vitest.dom.config.js`.

## 5. Ops / build / install

- `make build` = frontend + backend (`webkvm`) + cli (`webkvm-cli`). `make binary/dist` empaqueta tarball + 2 binarios + `SHA256SUMS`. `make deb/rpm` (nfpm), `make docker-build`.
- `make install-systemd`: instala en `/usr/local/bin`, guarda `.previous`, health-check 20s con auto-`rollback`. `make rollback` restaura. `make install` (completo), `install-systemd-force` (sin check), `install-caddy` (`SKIP_INSTALL=1` solo Caddyfile), `regen-cert`, `install-all`, `uninstall` (conserva `/opt/webkvm` y logs).
- Instalador canónico `packaging/standalone/install.sh`: detecta apt/dnf/pacman, instala runtime (libvirt/qemu/ovmf/swtpm), despliega binario precompilado (nunca compila en destino), escribe `config.json`, TLS, `enable --now`, health-check. Vars: `WEBKVM_*`, `NETWORK_MODE`, `NONINTERACTIVE`.
- `scripts/`: `setup-network.sh` (bridge/NAT, solo con flags), `generate-self-signed.sh`, `install-caddy-systemd.sh`, `detect-webkvm-endpoint.sh` (usado por Makefile, no hardcodear 8080), `smoke.sh` (E2E pool→volumen→define→start→teardown), `build-in-docker.sh`, `webkvm-backup.sh`, `check-i18n.*`, `check-undefined-components.*`.
- Systemd `scripts/webkvm.service`: `After libvirtd/network-online`, root, `DATA_DIR=/opt/webkvm`, `ExecStart=/usr/local/bin/webkvm`, hardening con `ReadWritePaths`.
- Docker: imagen `slaker1908/webkvm:latest`, `network_mode:host`, `privileged:true`, `pid:host`. Monta `/opt/webkvm` en misma ruta, `/dev:rslave`, `/var/run/libvirt`, sockets systemd, `/etc/passwd+shadow+group+pam.d:ro`. No bundlea libvirtd.
- CI `.github/workflows/`: `ci.yml` (frontend: lint+prettier+i18n+undefined+test+build; backend: libvirt-dev + reuse artifact frontend-dist + golangci-lint + `go test -race`; packaging: `test-installer.sh`), `release.yml` (tag `v*` → tarball+deb/rpm+SHA256 fail-closed), `docker-publish.yml`.
- Datadir `/opt/webkvm` es única fuente de estado (users, jwt.key, config, pools-meta). Backup sin qcow2/iso.

## 6. Estado actual

- **Cierre de la release 0.1.24 (2026-12-26, en local sin publicar)**. Última batería sobre el árbol final: backend 54/54 paquetes con `-race`, `go vet`, `golangci-lint` 0 incidencias y `govulncheck` 0 vulnerabilidades alcanzables; frontend 475 unitarias + 546 DOM, ESLint, Prettier, i18n, comprobaciones de textos/componentes y build `0.1.24`; `npm audit` 0 vulnerabilidades tras actualizar dos dependencias de desarrollo. Backend y frontend repetidos sobre los últimos cambios. El `.deb` final 0.1.24 se instaló en Ubuntu 24.04 sobre la versión pública 0.1.23-fix01 y el `.rpm` final en Fedora 44 sobre `0.1.24-rc.10`, conservando usuarios, `jwt.key` y el servicio activo; Debian ordena `0.1.23.fix01 < 0.1.24~rc.10 < 0.1.24`. `make release-check`, `actionlint`, `shellcheck`, `test-installer.sh`, `test-updater.sh`, `test-ha-stack.sh`, OCF (67/67) y el test de integridad del sysext pasan; integración del sysext en CI/release y artefactos finales con `SHA256SUMS` generados. El tag local `v0.1.24` sigue apuntando a `e481b84`; falta autorización para commit, recolocación del tag y publicación.

- **Cierre de ZimaOS e Incus (2026-12-26, en local sin publicar)**. `packaging/zimaos/` instala `webkvm_incus.raw` solo con su SHA-256 y carga AppArmor fail-closed; `WEBKVM_DISABLE_APPARMOR=false` es obligatorio en la configuración validada. Las 19 apps se probaron en ZimaOS 1.8.1 con LXC sin privilegios, `security.nesting=true` y AppArmor enforce. En ese kernel 6.18.9, `crun` puede bloquear `namespace_unlock` y paralizar el host: los aprovisionamientos usan `runc` solo en ZimaOS (`appliances.ProvisionForHost`) y conservan `crun` en los demás hosts. Docker se instala por APT firmado y huella fijada, las contraseñas iniciales usan CSPRNG, nesting exige opt-in, Beszel deja el emparejamiento del agente para su UI y n8n/Stirling/Uptime/Vaultwarden usan registros oficiales que no dependen del Docker Hub limitado. Un clon desechable completó RAUC A→B→A con persistencia y autorreparación de `/etc`; no fue una actualización online firmada del proveedor. La candidata de ese cierre fue `0.1.24-rc.9`; el cierre final es `0.1.24` (ver arriba).

- **Funciones añadidas a 0.1.24 (2026-12-22, en local sin publicar)**. Protección contra borrado y caducidad (`api/vm_expiry.go`; `RunVMExpiry` arranca desde `main.go`, no desde `NewRouter`, porque goleak vigila el paquete `api`). Copias cifradas (`backupcrypt/`, `backupstore/encrypt.go`): el nombre del archivo no cambia y el cifrado se detecta por la cabecera; `Target.PreviousKeys` conserva las frases anteriores. Ficheros sueltos (`backupfiles/`, `api/backup_browse.go`): los contenedores se leen del tar y las VM con `guestfish --listen`; el formato del disco sale de `domain.xml` y nunca se sondea. Tokens con alcance (`tokens/scopes.go`): lista de rutas permitidas; toda ruta nueva queda cerrada hasta añadirla, y `TestTokenScopesAgainstTheRealRouter` lo comprueba contra el router. Auditoría a syslog (`audit/forward.go`): `audit.log` es la cola y `audit-forward.json` guarda la última entrada entregada. Avisos del clúster (`ha/cluster_alerts.go`). `request()` del frontend tiene límite de tiempo (2 min las lecturas, 31 min los cambios); una lectura lenta debe pasar `timeoutMs`.

- **Migración y HA de VM KVM (2026-12-25, en local sin publicar)**. `libvirt/migration_files.go` hace lo que libvirt no hace al migrar: comprueba las redes del destino, rechaza pisar un disco con la misma ruta, lleva el CD de cloud-init y, con la VM apagada, NVRAM y TPM, separa el disco de una imagen base que solo tiene el origen y limpia el lado que sobra. Necesita `Pool.SetShell` (se pone en `main.go`). Un disco nuevo solo es una capa sobre la imagen base si están en el mismo sistema de ficheros. HA: `clone-max` y los nodos permitidos salen de `drbdadm dump` (`drbdHosts`), porque DRBD 8.4 solo admite dos nodos. Ese mismo DRBD llama `peer` al otro nodo y no acepta `drbdadm connect RES:NODO`: usar `nameDRBDPeers`. Una instancia parada y huérfana en `crm_mon` es lo que queda de un clon al bajar `clone-max`, no un fallo. Los agentes OCF van embebidos en `hainstall/ocf/`, copia de `packaging/ocf/` que vigila `TestAgents`. El HA de una VM exige el panel en HA (guía de HA, 8.6); en ese caso el nodo local también está registrado como remoto con `is_self`, y toda lista de destinos debe pasar por `withoutSelfDuplicates`.

- **Cloud-init y primer arranque (2026-12-25, en local sin publicar)**. `cloudinit.FromRequest` es la única conversión de la petición a `Config`; `h.checkCloudInit` valida una copia antes de crear nada y `h.resolveUserData` rellena snippets y variables (VM en `buildCloudInitSeed`, contenedores antes de `CreateDomain`). `cloudinit/merge.go` combina documentos: nunca pegar YAML detrás de YAML, porque de dos claves `runcmd` solo cuenta la última. El seed va en un CD `virtio-scsi` (Windows, SATA), porque el kernel `genericcloud` de Debian 12 no trae AHCI. La primera tarjeta nunca es `optional`: si todas lo son, networkd espera dos minutos en cada arranque. Las contraseñas van en `hashed_passwd`, que también vale para usuarios que ya existen. Matriz de 16 imágenes con DHCP e IP fija, en laboratorio. El DHCP de WebKVM usa `dhcp-ignore-clid`: el identificador de systemd-networkd sale del machine-id, que un clon comparte.

- **Consolidación 0.1.24 (2026-12-18, en local sin publicar)**: estado de sincronización de usuarios/equipos en API/CLI/Usuarios (`GET /api/users/sync/status`, `users sync-status`), clasificación de nodos antiguos con HTTP 405 como `upgrade_required` con cambios pendientes y reintento automático, preflight de CPU (`POST /api/vms/{id}/migrate/preflight`) y aviso en el diálogo de migración, verificación de copias de contenedores Incus marcada como `unsupported`, y `govulncheck` en CI + workflow semanal Security. Incluye la base de seguridad de 0.1.23-fix01 (Go 1.26.12, x/net 0.64.0, Vite 6.4.6). Validado en laboratorio con libvirt real el 2026-12-18: copia KVM con imagen base cacheada, restauración cruzada en otro host sin esa base, arranque hasta login, reescritura de NIC al puente elegido, verificación aislada en `webkvm-verify` (resultado `partial` sin `qemu-guest-agent`) y limpieza de capas base/instantánea al fallar o terminar. El 2026-12-19 se validó además en Ubuntu 24.04 LTS, Debian 13, Fedora 44 y Arch Linux: binario con `-tags libvirt_dlopen` (sin dependencias de versión de libvirt), instalador standalone y paquetes nativos (`.deb`, `.rpm`, PKGBUILD de referencia), alta/arranque/parada/borrado de VM KVM, `setup-network.sh` y persistencia tras reinicio.

- **Seguridad 0.1.23-fix01 (2026-12-18)**: parche de mantenimiento sobre v0.1.23; sube Go a 1.26.12 y los módulos `golang.org/x/*` (`x/net` 0.64.0) para corregir los HIGH de Trivy que bloquearon Docker Publish. Sin cambios de API, UI, almacenamiento ni HA.

- **Estabilidad 0.1.23 (2026-12-15)**: migración en vivo abortada antes de QEMU si la CPU no es compatible (`migration_dest_cpu_incompatible`), migración en frío rechazada con VM encendida (`migration_offline_running`), refresco de volúmenes de pools compartidos, repaso periódico de propiedad de discos, recuperación ante pánicos en la sincronización de usuarios/equipos y tombstones de equipos sin registro activo. Verificado en vivo entre dos nodos con CPU distintas con CPU compatible (`qemu64`) en vivo y CPU `host-passthrough` en frío. La release `v0.1.23` se publicó el 2026-12-18.

- **Interfaz (2026-12-12)**. Inventario compacto con métricas y acciones secundarias plegables, consola directa y barras por defecto. El detalle mantiene visibles las acciones de alimentación y eliminación. Redes y Multiconsola se adaptan al ancho disponible. Pendiente comprobar visualmente el nuevo diseño en el laboratorio.

- **Cloud-init (2026-12-12)**. Si el reloj repite una marca de tiempo, el almacén de snippets busca el siguiente ID libre bajo bloqueo. Una prueba con reloj detenido cubre tres altas y el rechazo de duplicados explícitos.

Para el historial detallado de cambios, releases y fases de desarrollo, consulta [CHANGELOG.md](CHANGELOG.md) y [CHANGELOG.es.md](CHANGELOG.es.md).

- **v0.1.21 (2026-12-11, en preparación)**: formación de clúster sin pasos manuales en Debian 13 y Ubuntu 26.04 (placeholder `corosync.conf`, `known-hosts` de pcs 0.12, `hosts-fix` para cloud-init, aparcado automático en los peers por SSH gestionada), nodos exentos del jail SSH y baneos heredados retirados al arrancar, preflight de red (puente/VLAN/MTU) al evacuar un nodo, y verificación de restauración a demanda y programada con `passed` demostrado en 24 s. Validado en dos clústeres de tres nodos, migración en caliente 1,8 s y caída real con watchdog. Límite: la HA por carga sigue exigiendo DRBD.
- **v0.1.20 (2026-12-11)**: copias sin éxitos falsos (`B-07` destino NFS/SMB sin montar, `B-08` inventario por ejecución y restauración estricta, `B-12` incremental con contenedores, `B-13` discos omitidos), guardarraíl de 3D cuando el host no puede cargar `libEGL`, librerías gráficas en instalador y paquetes, y reintento de la comprobación de versión en la tarjeta de actualización. Verificado en laboratorio: actualización desde el panel `v0.1.17-fix01 → v0.1.19` (checksum, reinicio, rollback) y recorrido con Playwright sobre una instalación nueva con el guardarraíl de NFS fallando como debe.
- **Preparación de CI antes de publicar (2026-12-11, cambios locales)**: se reprodujo `ci.yml` fuera de GitHub para reducir el riesgo de un primer run rojo. `actionlint` limpia los tres workflows (sintaxis, expresiones, entradas de las acciones y shellcheck de cada `run:`). El job de backend se ejecutó con la caché de Go vacía (`go clean -cache`) y el artefacto de frontend colocado a mano en `backend/internal/frontend/dist`, como hace `download-artifact`: golangci-lint v1.64.6 en 50 s (límite 5 min) y `go test -p 1 -race -coverprofile -covermode=atomic ./...` verde. El job de frontend se ejecutó con el Node 24 de CI (aquí hay 20): lint, prettier, i18n, hardcoded-es, componentes indefinidos, 452 unit, 472 DOM, build y guardia de versión, con un bundle byte a byte igual al de Node 20. El `.rpm` se instaló de verdad en un Fedora 43 desechable con `dnf`: dependencias resueltas con los nombres de Fedora, `systemctl enable --now webkvm` activo y `/api/health` en 0.1.19. Sigue sin probarse el runner real de GitHub, los workflows de release/docker (solo corren con tag) y CodeQL; la única forma de cerrarlo es un repo privado desechable con el árbol.

- **PBS verificado contra servidor real (2026-12-11, cambios locales)**: el destino `pbs` se probó contra un Proxmox Backup Server 4.2.0 instalado en una VM del laboratorio (datastore `wk-test`, usuario `webkvm@pbs` con `DatastoreAdmin`, TLS pinneado por huella): alta del destino con `POST /api/backup/targets` (201) y test con `ok:true`, backup real de un contenedor (`files=2`, snapshot `host/webkvm` con nota `webkvm-run=`), listado con el nombre sintético `webkvm-pbs-<run>.pxar`, restore completo y `restore-as-vm` que arranca el contenedor restaurado, borrado por ejecución (`snapshot forget`, PBS queda a cero) y negativos (contraseña mala, huella mala y PBS parado responden `ok:false` en <1 s sin filtrar secretos; `GET` del destino nunca devuelve la contraseña). Salieron dos fallos reales, ya corregidos: el restore no asociaba el nombre sintético del listado con su ejecución (“PBS restore file not found” después de descargar el snapshot entero) y la comprobación de seguridad del tar rechazaba los enlaces simbólicos normales de un rootfs real (`/etc/alternatives`, `/etc/ssl/certs`), lo que impedía restaurar cualquier contenedor. Ahora se aceptan los enlaces absolutos y los relativos que se quedan dentro, y se siguen rechazando los miembros escritos a través de un enlace absoluto, los hardlinks absolutos y las rutas que escapan. El servidor de prueba se destruyó al terminar; el cliente `proxmox-backup-client` queda instalado en el mini (requisito del destino).

- **Migración desde Proxmox VE (2026-12-08, cambios locales)**: paquete `internal/pve` (sin CGO, usable desde el CLI) que lista guests con un token de API y hace el trabajo de ficheros por SSH: `vzdump`, `vma extract`, `qemu-img convert -O qcow2` y transferencia SFTP en un directorio temporal con limpieza garantizada. Las VMs se convierten a un `.tar.zst` con la misma forma que un export nativo (`domain.xml`, `disks/`, `manifest.txt`) y entran por `ImportDomain`; los contenedores van como el `.tar.zst` de vzdump y los convierte `internal/vzdump`. Usos: apartado propio **Migración** en el menú (solo admin), que lista los nodos preparados en `pve-sources.json` (0600) con comprobar y desconectar por nodo, y `webkvm-cli pve list|import|preflight|discover` sobre ese mismo fichero. La página es un asistente por pasos con tres vías de conexión (contraseña de root, token propio o preparar el nodo a mano con los comandos `pveum` y la clave del clúster) y permite marcar varios invitados para importarlos en secuencia. Antes de migrar, `POST /api/pve/sources/{host}/preflight` comprueba invitado, herramientas, espacio, pool, nombre y red (la CLI lo expone como `pve preflight`, con código 1 si algo falla); la carpeta temporal del nodo se elige con `temp_dir`/`--temp-dir` y se valida como ruta absoluta simple, porque llega a un comando de shell; `POST /api/pve/discover` (solo admin y auditado) escanea el /24 de las interfaces del servidor en el 8006 y confirma con el endpoint de versión de Proxmox. Conectar un nodo pide solo su dirección y la contraseña de root: `POST /api/pve/probe` devuelve la huella del host para confirmarla y `POST /api/pve/sources` autoriza la clave del clúster, crea el rol/usuario/token y fija el certificado de la API; desconectar lo retira todo, incluida la clave de `authorized_keys`. Verificado en el mini PC real con una VM y un contenedor migrados, importados y arrancados; el XML generado pasa `SanitizeDomainXML`. La interfaz se emite como `type='bridge'` porque las redes de WebKVM son puentes. No se migran snapshots, variables EFI ni estado del TPM; el vCPU sigue `host-passthrough`. El token debe crearse sin separación de privilegios (`privsep 0`), y fail2ban en el nodo puede bloquear al servidor WebKVM. Un contenedor sin systemd no acepta apagado ordenado tras migrarse: hay que forzarlo. Guía: `docs/PROXMOX-MIGRATION.md`.

- **Auditoría Playwright (2026-12-08, cambios locales)**: el diálogo exige detener los contenedores Incus activos antes de eliminarlos; al guardar vCPU KVM en marcha, la pestaña indica que debe apagarse y arrancarse. Se corrigieron los contadores de alertas y opciones de CPU, y MultiView usa títulos traducidos, nombres accesibles y estados pulsados en sus controles. Al eliminar instancias locales se limpian sus históricos y agregados de métricas; las muestras anteriores tardías se descartan. Pendiente comprobar el borrado con discos seleccionados.

- **Uso real de pools Incus (2026-12-08, cambios locales)**: un pool `dir` de Incus mide el tamaño de su propia carpeta (solo ficheros regulares, sin seguir enlaces, con presupuesto de 5 s/3 M entradas y caché de 60 s) y deja de ser `usage_unknown`; la tarjeta muestra "Contenido del pool", la disponibilidad y el desglose como los pools de libvirt. Si el recorrido no termina, el pool sigue como "uso no reportado" en vez de publicar una cifra parcial. El desglose usa ese contenido cuando Incus no informa uso por volumen.

- **Integración del repaso de seguridad de CodeRabbit (2026-12-09, cambios locales)**: se incorporaron los 58 PRs abiertos del bot en un árbol aparte, resolviendo la composición de sus parches (varios reescribían los mismos helpers). Cubren login CSRF (JSON + origen), MFA atado a época con persistencia antes de emitir cookies, contadores WebAuthn, revocación durable y rate-limit de refresh, tickets de consola por nodo/VM, autorización de ejecución e historial por workload canónico, propiedad de volúmenes y adjuntos, cuotas con volúmenes sueltos e importaciones con rollback, backups con host keys SFTP y escrituras acotadas, límites de cuerpo/tiempos de lectura, cloud-init de un solo paso, publicación atómica de appliances y CLI con TLS verificado. Desviación: el clon KVM se cobra al llamante, no al dueño origen, para no permitir gastar la cuota ajena; se retiró el test del barrido por nombre al sustituirse por limpieza por volumen exacto. Verificado con `go test ./...`, `golangci-lint` 0 issues, 452 unit + 468 DOM, i18n 5778×3 y despliegue en el mini con health, listado de VMs, browse PVE real y login same-origin/cross-origin (401/403).

- **Explorador, exportación inversa y snapshots (2026-12-09, cambios locales)**: `POST /api/pve/sources/{host}/browse` (solo admin) recorre carpetas del nodo por la conexión SSH fijada con `ls -1Ap`, valida la ruta (absoluta, limpia, sin `..`, sin controles, `/proc` `/sys` `/dev` denegados), corta a 500 entradas y 5 s, y devuelve `parent` y el espacio libre con `df -Pk`. `POST /api/pve/export` (solo admin) exporta un contenedor Incus a un nodo Proxmox: VMID libre vía `pvesh get /cluster/nextid` (con respaldo por `pct status`), `vzdump.ExportToProxmox`, comprobación de espacio, subida SFTP con verificación de tamaño, borrado del parcial si falla, auditoría `pve.export`, timeout de 10 min y sin parar ni arrancar el origen; las VMs KVM quedan fuera porque Proxmox exige VMA. El frontend añade `PveFolderBrowser` junto a `temp_dir` y una tarjeta «Exportar a Proxmox»; los snapshots se listan por nombre en inventario, preflight e informe, con aviso de que no viajan, y la casilla de autostart se rotula «Arrancar al reiniciar el nodo» porque solo pone `boot.autostart`. Verificado contra el nodo real: browse de `/var/lib/vz/dump` con 304 GB libres, export de un contenedor de prueba a `/var/tmp` (109 MB, `vzdump-lxc-111-…`) y reimportación del archivo resultante (HTTP 201), con todos los temporales borrados.

- **Elección de red al importar (2026-12-09, cambios locales)**: los diálogos de importación LXC y el paso 4 de Migración ofrecen mantener la IP, DHCP o una IP estática nueva; el conversor reescribe `etc/network/interfaces` y avisa si la IP ya está en la LAN (ARP/ICMP/TCP). La copia recibe MAC nueva salvo `keep_mac`. Corregido el PUT a Incus que fallaba con «Volatile idmap keys can't be deleted» y bloqueaba red/autostart. Verificado con AdGuard real: import con IP .173/.174 sin tocar bash (eth0, gateway, DNS) y aviso de colisión al importar en modo mantener.

- **Red en LXC migrados (2026-12-09, cambios locales)**: el importador de vzdump ya no descarta `net0`: crea la NIC con nombre, MAC y `parent` (vmbrN → brN), y conserva `unprivileged`, `nesting` y `onboot`. La IP no se pone en la NIC (Incus la rechaza en bridges no gestionados); vive en el `interfaces` del contenedor. La exportación inversa genera `net0` para que el round trip no la pierda. Verificado con AdGuard real (CT 103): importado por la API, arrancado con IP de prueba, DNS resolviendo y gateway accesible; el original siguió corriendo en .3.

- **Endurecimiento de cuentas (2026-12-08, cambios locales)**: mínimo 12 caracteres, bcrypt coste 12 con rehash transparente (reverifica la contraseña bajo lock para no pisar un cambio concurrente), códigos de respaldo TOTP hasheados con bcrypt y migración automática de los que estén en claro, y comparación dummy al coste actual para cuentas inexistentes, inactivas y hashes heredados. Decisión y motivos en `docs/security/USER-MANAGEMENT-HARDENING.md`. Se rechazó cifrar el secreto TOTP sin KMS (la clave viajaría en el backup, que ya lleva `jwt.key`) y el bloqueo global por cuenta (DoS contra el único admin).

- **Comando de huella y responsive (2026-12-08, cambios locales)**: el asistente de migración y la ayuda de acceso al clúster imprimen `for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done` (ssh-keygen solo acepta un `-f`; el glob fallaba con «Too many arguments»). Barrido de 16 rutas × 12 anchos sin desbordes: en Networks las etiquetas largas de bond envuelven, las tarjetas de nodo van a una columna hasta `lg`, y la tira de pestañas de Storage cabe a 1440 px con iconos solo desde 1560 px. Verificado en la app real con emulación táctil.

- **Auditoría de bugs y segunda pasada de diseño (2026-12-08, cambios locales)**: cerrados cuatro huecos de permisos y datos (lista blanca de `mode` en la migración, pertenencia a equipos al comprobar volúmenes, propiedad del disco en `UpdateDisk`, guardado concurrente de nodos Proxmox), cuotas en copias y movimientos, propiedad del clon para quien lo pide, `known_hosts` con `[host]:puerto`, IPv6, ruta por defecto solo en pools `dir` y preflight que ya no dice `ok:true` sin comprobar. El sistema de diseño separa `--primary` (texto y tintes, brillante) de `--primary-strong` (relleno de botones, oscuro y con 5:1 con blanco); el acento de los temas oscuros sigue brillante para los 383 usos de `text-accent`. El asistente de migración mantiene visible `Continue` a 390 px, la tira de pestañas de Storage es `role=tablist`, y la lista de VMs no repite los botones de primer uso cuando está vacía. `frontend/src/lib/designTokens.test.js` fija el contrato: 4,5:1 entre `--primary-strong` y blanco, `--accent` sobre `--card` y 3:1 del anillo, y prohíbe `bg-accent` con texto blanco.

- **Accesibilidad y tipografía (2026-12-08, cambios locales)**: los bordes de campo van a 3:1 en zinc, OLED y claro (`--input`); el cajón móvil tiene `aria-expanded`/`aria-controls`, cierra con Escape y retiene el foco; el título de `EmptyState` es `h2`; las descripciones de página usan dos líneas y los pasos del asistente envuelven. El texto funcional sube de 10 a 11 px (barra lateral, contadores, badges de estado, login), las etiquetas de grupo van en minúscula, `transition-all` pasa a `transition`, los iconos decorativos llevan `aria-hidden`, se aplanan cinco tarjetas anidadas y se borran los degradados muertos de `incusImages.js`. El asistente de Proxmox muestra la preparación manual como dos tareas marcables que se pliegan al completarse.

- **Objetivos táctiles (2026-12-07)**: una regla para punteros gruesos lleva a 44 px botones, enlaces, campos y etiquetas; ningún badge baja de 10 px, el texto recortado lleva `title` y la barra de pestañas de Almacenamiento difumina el borde que aún tiene pestañas. Auditado en 17 rutas a 390 táctil y 1280, claro y oscuro.

- **Propiedad de volúmenes y rol vivo (2026-12-07)**: los volúmenes registran dueño y grupos en `DATA_DIR/volumes.json`; redimensionar, mover, montar un disco existente y el barrido de discos al borrar una VM exigen propiedad, y los volúmenes no atribuibles siguen admin-only (el primer arranque migra desde los montajes y lo registra en el log). El rol de autorización se relee del usuario en cada petición, también en tokens y tickets. La visibilidad de pools falla cerrado y el arranque exige almacén de usuarios. Un test estático falla si una ruta mutante no lleva guardia. Los grupos son equipos en `DATA_DIR/teams.json` con API admin y membresía real (migración única; el equipo manda sobre la lista heredada). La cuota de disco se reserva en proceso durante el alta de VM (también con disco existente) y el informe de cuota expone un cubo `unassigned`. Borrar un equipo retira su nombre (`retired` en `teams.json`) para que la lista heredada no devuelva el acceso, y el barrido de discos conserva la propiedad de los discos que no borra.

- **WebAuthn WK-04 (2026-12-06)**: login discoverable sin enumeración de usuarios, origen derivado del host o configuración explícita, y límite global de ceremonias pendientes.
- **Arranque systemd (2026-12-06)**: las unidades nuevas toleran la ausencia de `/etc/webkvm` y `/var/lib/libvirt`; el actualizador standalone crea el directorio antes de detener el servicio. Validado en una VM Debian 13 desechable con el binario y la unidad reales: arranque sin directorios, fallo `226/NAMESPACE` de la unidad anterior, recuperación al crear el directorio y actualización real que repara y pasa salud.

- **Almacenamiento 0.1.18-fix01 (2026-12-07)**: un pool `dir` de Incus reporta el uso como desconocido (`usage_unknown`) porque su API devuelve `null` por volumen y el usado del sistema de ficheros por pool; la tarjeta y la pestaña LXC dicen "uso no reportado" y la métrica de asignación omite el pool. Un pool de libvirt en marcha con la ruta de otra instancia no se redefine: se registra `pool_path_conflict` y se deja como está. El alta de pool que falla registra nombre, tipo, propósito, ruta y causa.
- **Lote council (2026-12-04)**: el panel de tareas distingue carga, fallo y vacío; permite reintentar y conserva datos anteriores tras un fallo. El histórico de métricas reserva las series por muestras presentes, con regresión de asignaciones y de series dispersas. Baseline local reproducible: `cd backend && go test -mod=readonly ./internal/metrics -run '^$' -bench '^BenchmarkHistory' -benchmem -count=3`. Mide operaciones sintéticas y asignaciones, no RSS total ni RAM de las VMs.
- **HA #8 pendiente de cierre**: la identidad aprobada se verifica antes de `pcs host auth`, pero en una conexión distinta; los mocks verdes no prueban que la conexión de `pcs` esté vinculada a esa identidad. No dar por resuelto el hallazgo ni CodeQL sin cerrar esa separación y validar interoperabilidad.
- **Retención de copias (2026-12-04)**: una ejecución puede pertenecer a varias cadenas incrementales. Si falta información para verificar las dependencias, la retención del destino se detiene. Un borrado parcial conserva el catálogo para el reintento.
- **Recuperación del actualizador (2026-12-04)**: systemd y la comprobación de salud comparten la ruta de recuperación; el actualizador informa si el binario anterior realmente vuelve a funcionar. Las releases nuevas publican `webkvm-update` con checksum. Para versiones standalone anteriores hay un paso de transición en la guía de instalación.
- **Actualizador (2026-12-04)**: Estado del sistema compara el commit compilado con la rama remota de GitHub que sigue el checkout. Si no puede consultarla, conserva la acción manual sin anunciar un commit. El actualizador incorpora al binario el commit compilado.
- **Auditoría de UI (0.1.16)**: la app ya no afirma estados falsos: uptime del host (`host_uptime_sec`), RAM con `MemAvailable`, uso por pool sumando volúmenes, gateway desde la ruta por defecto, red aplicada leída del XML, detalle en `vm.update`, y el asistente de contenedor falla cerrado si Incus está apagado.
- **Ajustes y endurecimiento de altas (2026-12-03)**. Ajustes traduce etiquetas y ayudas a en/es/ca. El sudo sin contraseña de Cloud-Init y el nesting de Incus requieren una selección explícita. El preset Ansible activa sudo sin contraseña y muestra un aviso. El passthrough PCI de KVM requiere IOMMU y el diagnóstico indica cuándo faltan datos. Para 9p, la API ya limita las rutas a pools conocidos. La resolución de enlaces simbólicos en nodos remotos queda pendiente.
- **Incus y altas parciales (2026-12-03)**. El backend local registra altas, bajas y cambios externos de Incus por proyecto. El socket se reconecta con backoff. Las altas confirmadas devuelven el ID y un aviso si falla una consulta posterior. KVM prepara el disco raíz antes de definir la VM.
- **Alta y edición de instancias (2026-12-03)**. El asistente tolera reenvíos durante el alta, KVM comprueba si el disco elegido está en uso y comunica la disponibilidad de SPICE. Cloud-init admite contraseñas de 6 a 64 caracteres. El editor de contenedores aplica cambios de vCPU vía Incus y la API registra el guardado en `vm.update`.
Pendiente conocido (cola larga, baja visibilidad): los god-objects históricos ya están descompuestos (`Storage.svelte` 516L → 14 componentes en `lib/components/storage/`, `api/storage*.go` en 7 submódulos, `domain.go` en submódulos). Quedan restos de `exec.Command` sin `CommandRunner` en la capa API/host (`host_disks`, `host_netplan`, `host_updates`, `image_hub`, `services`, `system`, `console_serial`, `backupstore/net_mount`, y el `xz` de `appliances.go`) y pollers `setInterval` puntuales (AuditLog, Backup, Firewall, MultiView, Nodes, Status, VmList, SecurityJailTab) para señales que SSE no cubre (progreso de jobs, logs, estado de firewall). Ninguno es bloqueante.

## 7. Cómo seguir desarrollando

1. Rama por fase desde `main`. Cambios locales, sin push salvo que se pida.
2. Dev: `make dev-backend` + `make dev-frontend`. Build completo: `make build`. Limpieza: `make clean`.
3. Antes de dar por hecha una tarea:
   - Backend: `cd backend && go test -short ./...` (y `go vet` / golangci si se tocó API/auth/libvirt). Nuevo `exec` → vía `CommandRunner` + test con `MockRunner`.
   - Frontend: `cd frontend && npm test && npm run test:dom`, `npm run build`, `bash ../scripts/check-i18n.sh`, `bash ../scripts/check-undefined-components.sh`.
   - Si se tocó install/docker: `packaging/standalone/test-installer.sh` y/o `smoke.sh`.
4. Convenciones: no re-monolitizar `vm-detail/` ni `domain_*.go`; handlers vía `compute.Backend`; errores sin `panic`; strings UI con clave en en+es+ca; `localStorage` con clave `webkvm.*`.
5. Al cerrar fase: actualizar este archivo (§6 + fecha) y `CHANGELOG.md` si hay cambio visible. No editar `frontend/dist/` ni `backend/internal/frontend/dist/` a mano.
6. Comandos útiles:
   `systemctl status webkvm` · `journalctl -u webkvm -f` · `curl -kfsS https://127.0.0.1:8080/api/health`
   `webkvm-cli vms list` · `webkvm-cli --json vms list | jq .`

## 8. Archivos de referencia rápida

- Entradas: `backend/cmd/server/main.go`, `backend/cmd/cli/main.go`, `frontend/src/main.js`, `frontend/src/App.svelte`
- Router/API: `backend/internal/api/router.go`, `frontend/src/lib/router.svelte.js`
- Auth/seguridad: `backend/internal/auth/jwt.go|ticket.go|vnc_ticket.go|rbac.go`, `SECURITY.md`, `docs/runbooks/SECURITY-MODEL.md`
- Dominio: `backend/internal/libvirt/domain*.go`, `backend/internal/compute/backend.go`
- UI clave: `frontend/src/routes/VmDetail.svelte`, `frontend/src/lib/components/vm-detail/`, `TerminalPanel.svelte`, `MultiView.svelte`, `TaskDrawer.svelte`, `frontend/src/lib/stores/events.svelte.js`, `frontend/src/lib/i18n.svelte.js`
- Ops: `Makefile`, `Dockerfile`, `docker-compose.yml`, `scripts/webkvm.service`, `packaging/standalone/install.sh`, `docs/runbooks/RUNBOOKS.md`
- Historia: `CHANGELOG.md`, `AUDIT_IMPROVEMENTS.md`

## UI/UX guidelines

When working on UI/UX components, visual design, transitions, or animations:

- Never animate keyboard-driven high-frequency actions (e.g. quick search, Command Palette).
- Use custom ease-out curves (`cubic-bezier(0.23, 1, 0.32, 1)`) for UI entries; avoid sluggish `ease-in`.
- Buttons should provide subtle press feedback (`:active { transform: scale(0.97) }`).
- Animate only `transform` and `opacity` to avoid layout thrashing and stay on the GPU compositor.
- Duration budget: 150–250 ms for dropdowns and popovers; modals and drawers up to 300 ms.
- Popovers scale from their trigger origin (`transform-origin: var(--transform-origin)`).

## Releases and updates

- Release checklist: `docs/RELEASING.md` (ES: `docs/RELEASING.es.md`). Tag format: `v0.1.13`; release/Docker workflows trigger on `v*`.
- Native installs update from `/#/status`. The backend requires `WEBKVM_ALLOW_UPDATE=1`, verifies `SHA256SUMS`, keeps `webkvm.previous` and health-checks with rollback. Docker pulls a new image instead.
- The UI button updates only the node serving the panel. HA clusters must update every node through Pacemaker; see `docs/runbooks/HA-CLUSTER.md` section 12.11.
- After an in-place update, existing VMs receive the AppArmor workaround lazily on the next start, revert or snapshot delete; `WEBKVM_DISABLE_APPARMOR=0` keeps AppArmor.
