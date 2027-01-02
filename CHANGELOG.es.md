# Changelog

Todos los cambios notables de este proyecto se documentan en este
fichero, siguiendo [Keep a Changelog](https://keepachangelog.com/es/1.1.0/)
y [Semantic Versioning](https://semver.org/lang/es/).

Versión en inglés: [CHANGELOG.md](CHANGELOG.md).

## [Sin publicar]

## [0.1.28-fix01] — 2027-01-02

- Cerramos la alerta CodeQL #184 (`go/path-injection`) confinando las rutas de los históricos de métricas a su directorio en borrado, renombrado y volcado. Se mantiene la validación existente del nombre de fichero; la comprobación de contención tiene un test unitario.
- Sin cambios de API, interfaz, almacenamiento ni HA.

## [0.1.28] — 2027-01-01

- Actualizamos chi y SFTP y corregimos cuatro avisos en las dependencias del frontend.
- Docker verifica el SHA-256 de Go y fija las imágenes base por digest. Docker y Make usan el archivo de bloqueo de npm sin ejecutar scripts de instalación.
- En `imgsafe`, cada proceso de qemu-img tiene un límite de espacio virtual de 2 GiB y límites de salida. Requiere setpriv y prlimit de util-linux. Conserva el usuario del servicio.
- Compose activa no-new-privileges. En ZimaOS el servicio web pierde cuatro capacidades más. El asistente de Incus prepara los archivos fuera del volumen de la aplicación y exige las dos sumas al descargar.

## [0.1.27] — 2026-12-31

Correcciones encontradas usando WebKVM en un laboratorio ZimaOS como lo haría un usuario normal: todas las páginas, todas las apps incluidas y los roles de administrador, operador y observador.

### Corregido

- El RPM recomienda `bridge-utils`, `btrfs-progs` y `f2fs-tools` para que DNF pueda instalar WebKVM en Rocky Linux 9 sin repositorios adicionales. Para formatear discos en Btrfs o F2FS sigue haciendo falta la herramienta correspondiente.
- pfSense CE 2.7.2 se instala desde una ISO archivada en el espejo de Naho. WebKVM comprueba su SHA-256 y la monta como CD junto a un disco vacío. Usa la consola gráfica y una LAN aislada.
- **Buscador (Ctrl+K)**: pulsar Intro tras escribir el nombre de una máquina en marcha la apagaba, porque «Detener» salía primero. Ahora sale primero la máquina, y detenerla o arrancarla informa del resultado. Además, esas acciones iban al nodo equivocado con los contenedores Incus.
- **Contenedores en redes de libvirt**: crear o editar un contenedor con una red como `default` fallaba. La API lo conecta ahora al puente de esa red.
- **Copias de máquinas KVM encendidas en ZimaOS**: fallaban con `Failed to connect socket … libvirt-sock`. El servidor pasa ahora su URI de libvirt a `virsh`.
- **Redes**: ya no se puede borrar una red que usan instancias (`409`, con sus nombres), ni crear una red NAT o aislada con la subred de otra interfaz (`409 network_subnet_in_use`). El formulario propone una subred libre y un rango DHCP acorde.
- **Pestañas abiertas tras actualizar**: las páginas dejaban de cargar hasta refrescar el navegador a mano. El panel se recarga solo cuando el servidor tiene una versión nueva.
- **Importar y exportar OVA**, reescrito. Un OVA dañado devuelve `400` en vez de dejar una máquina a medias.
- **Renombrar una instancia** conserva sus programaciones, alertas, destinos de copia y métricas. Renombrar una encendida devuelve `409`.
- **Consolas**: noVNC y la consola serie se reconectan tras un reinicio sin perder teclas, y la terminal de los contenedores sigue el tamaño de la ventana.
- **Editar el hardware**: todos los valores se comprueban antes de renombrar o redefinir nada, y los errores devuelven `4xx`. Cambiar entre q35 e i440fx quita la disposición PCI anterior.
- **Unidades de CD**: expulsar un disco que usa el invitado lo explica (`409 cdrom_locked`), y quitar la unidad de una máquina encendida pide apagarla antes.
- Con libvirt 9.9 o posterior se puede restaurar una instantánea de disco tomada con la máquina encendida. Apaga la máquina antes de restaurar. Al alternar entre instantáneas se conserva la cadena de discos.
- **Instantáneas, verificación de copias y restauraciones**: los contenedores tienen su pestaña de instantáneas, la verificación ya no se queda «en curso» si el reloj del navegador difiere, y sus resultados están traducidos.
- **Ficheros con espacios o paréntesis** (`Win (1).iso`): funcionan en todas las rutas.
- **Interfaz**: los mensajes ya no muestran `&quot;`, la IP aparece sola tras arrancar, las credenciales de las apps incluyen un enlace que funciona, vuelve a verse el último botón del diálogo de despliegue, la tienda cabe en el móvil y una máquina borrada muestra una explicación y cómo volver.
- **Métricas**: muestran la memoria que usa de verdad el invitado, y el tiempo activo es correcto tras un reinicio.

### Añadido

- **Idioma del teclado en noVNC**, por usuario en Cuenta y, si una máquina es distinta, en su propia consola. Sin elegirlo no se convierte nada. SPICE no se convierte.
- **Perfil ZimaOS**: con `WEBKVM_ZIMAOS=1` la interfaz oculta lo que ZimaOS no permite (firewall del host, terminal del host, ZFS, discos físicos, VFIO y actualizaciones del host). No es un control de acceso: la API no cambia.
- **Más sistemas en la tienda**: OpenMediaVault, TrueNAS, VyOS y ZimaOS se instalan desde su ISO verificada en un disco vacío; FreeBSD y Flatcar reciben su propia configuración de primer arranque.
- **Apps de la comunidad que piden datos**: muestran esos campos antes de desplegar, y el catálogo elige un solo sistema cuando el lanzador ofrece Alpine y Debian.

### Cambiado

- **Observadores y operadores** solo ven las acciones que permite su rol. Antes la interfaz las ofrecía y el servidor respondía `403`.
- Las apps con Docker piden el anidamiento de forma explícita al desplegarse en un contenedor, y reciben al menos 1 GB de RAM y 10 GB de disco en una máquina virtual.
- Unos 60 textos que estaban fijos en inglés o en español ya se traducen (inglés, español y catalán).

### Seguridad

- `raw_idmap` y los proxies que escuchan en `unix:` son solo para administradores, porque dan acceso al host.
- Se validan los nombres de las características de CPU: un texto libre ya no puede acabar como XML de libvirt.

## [0.1.26] — 2026-12-31

- **Corregido el despliegue de apps comunitarias (helper scripts, barrido real de 55 apps)**: upstream movió su biblioteca de helpers de `ProxmoxVE/misc/tools.func` (ahora 404) a `core/lib/tools.func`, y el shim de WebKVM seguía descargando la URL antigua, por lo que todas las apps de la tienda basadas en helper scripts fallaban al descargar. El shim carga ahora la biblioteca actual y exporta `LOCAL_IP` tras esperar la red (177 instaladores construyen URLs y `server_name` con él; sin él 2FAuth escribía `APP_URL=http://` y fallaba). Desplegando 55 apps se encontraron y corrigieron más fallos del shim: esperar IP con `ip`/ruta en vez de `hostname -I` (BusyBox en Alpine no tiene `-I`, rompía todos los helpers Alpine); preaceptar instaladores de terceros con `var_external_installer=yes` de upstream (Pi-hole salía con «No terminal to confirm»); fijar User-Agent vía `.curlrc` en `CURL_HOME` para que forjas como Codeberg dejen de responder 403 (Forgejo); instalar `bzip2`/`unzip` como prerrequisitos (TeamSpeak `tar -xf .tar.bz2`); proporcionar `/etc/timezone` y `validate_tz`/`set_timezone` para scripts como NPMplus; y esperar a `cgroups` de OpenRC antes de arrancar Docker en Alpine. Verificado en vivo en ZimaOS: 50/55 con provision `ok` (2FAuth HTTP 200, Actual Budget HTTPS 200, Forgejo 200, Pi-hole, TeamSpeak, NPMplus con Docker sano, tres helpers Alpine, base Ubuntu, stacks PHP/Node/Python/Go/MariaDB/PostgreSQL/Redis y más); las otras 4 solo superaron el timeout de prueba durante compilaciones/descargas (Vaultwarden Rust, Gatus Go, n8n npm, archivo Kiwix) y Tinyauth exige una URL de app que ningún instalador puede adivinar.
- **Los clones Incus reciben una identidad nueva**: `IncusBackend.CloneDomain` elimina las claves `volatile.*` del origen salvo `volatile.base_image` en la petición de copia. Antes un contenedor clonado heredaba la MAC del NIC, UUID, idmap e instance-id de cloud-init del origen, y arrancarlo fallaba con `MAC address "…" already defined on another NIC`. Test unitario del filtrado; verificado en vivo: el clon arrancó con su propia MAC.
- **4xx coherentes en conflictos esperados de ciclo de vida Incus**: detener una red gestionada por Incus devuelve `409` en vez de `500`; arrancar una instancia ya en marcha mapea a `409` (`ErrDomainAlreadyRunning`) y apagar una ya parada devuelve `409` (como KVM) en vez de `500`.
- **Página Firewall en hosts sin gestión del firewall del host (ZimaOS)**: el `503` de `/api/firewall/host` ya no muestra un aviso rojo «subsystem not initialized» ni un editor inútil; la página muestra un aviso claro de «no disponible en este equipo» y oculta las acciones. Test DOM añadido.
- **Jail: desactivarlo libera los baneos existentes**: `Jail.IsBanned` respeta `config.Enabled` y `UpdateConfig` limpia baneos activos, contadores de fallos, el fichero persistente de baneos y los conjuntos de nftables al apagar el perímetro o un jail concreto (también libera los baneos del jail desactivado). Antes un jail desactivado seguía rechazando IPs baneadas hasta su caducidad o hasta borrar `jail-bans.json` a mano. Test unitario `TestJail_DisablingClearsExistingBans`.
- **Instalaciones Docker/ZimaOS: la actualización desde la app apunta a la App Store**: dentro de un contenedor `POST /api/system/update` responde `409 container_update` y `/api/system/status` informa `update_mode=container`; la página Estado muestra la versión disponible y el aviso de App Store/compose en lugar de un botón que no podría funcionar.
- **Estado en Docker/ZimaOS: sin falsos «no instalado»**: si systemd no es accesible desde el contenedor, las filas de libvirt e Incus usan la conexión/versión real del backend, se sondea `webkvm-incus.service` del sysext de ZimaOS y las filas dnsmasq por puente solo aparecen en redes Linux gestionadas por WebKVM.
- **Capacidades del host con la URI configurada de libvirt**: `hostcaps.SetURI` registra la URI efectiva del backend y la pasa como `LIBVIRT_DEFAULT_URI` a `virsh` aunque venga de la configuración/UI y no del entorno; la versión de QEMU se deduce del tipo de máquina `pc-q35` si el binario de QEMU no está en el contenedor. Verificado en vivo en Docker: `parsed=true`, `spice_supported=true`, QXL ofrecido, QEMU 10.2.
- **Incus opcional en ZimaOS: bootstrap embebido en la imagen**: `webkvm_incus.raw`, `SHA256SUMS`, el instalador y `packaging/zimaos/incus-bootstrap.sh` (publicado como `webkvm-incus-bootstrap.sh`) se empaquetan en `/usr/share/webkvm-incus/`. El sidecar de la variante `+ Incus` ejecuta ese script, así que el primer arranque y la instalación sin red ya no dependen de descargar de GitHub; mantiene el respaldo de assets de release, verifica el checksum, crea `incusbr0` y escribe el progreso en `/DATA/.webkvm/incus-bootstrap/status.json`. WebKVM lo expone como `platform.incus_bootstrap` en `/api/system/status` y la página Estado muestra Preparando, Listo o Error.
- **Documentación de ZimaOS reorganizada**: `packaging/zimaos/README.md` explica primero la instalación y actualización desde la App Store (ambas variantes, `+ Incus` automático) y deja la preparación manual de Incus como método avanzado.
- **Tests y herramientas**: los binarios de test bajan el coste de bcrypt a 4 con `WEBKVM_TEST_BCRYPT_COST` (producción mantiene 12), reduciendo `internal/user` de ~27 s a ~2 s y acelerando la suite `-race` de `internal/api`. `scripts/check-i18n.mjs` reconoce prefijos de clave guardados en variables o plantillas (claves sin uso informadas 637 -> 284; su poda queda aplazada porque algunas búsquedas siguen siendo dinámicas).

## [0.1.25] — 2026-12-27

- **Validación en laboratorio ZimaOS y correcciones de redes nativas, tienda, consola y copias** (probado en vivo en una VM limpia de ZimaOS 1.8.1 en Proxmox, una imagen de laboratorio): las **19/19** apps de la tienda se desplegaron y respondieron HTTP; **59** plantillas Linux distintas `images:` se crearon, arrancaron y verificaron con ejecución; Docker en LXC, cloud-init con IP estática, tráfico LAN por macvlan, reversión de instantánea, clon a macvlan, restauración de copia cifrada a pool Incus, consola interactiva por WebSocket y un reinicio completo de ZimaOS (recuperación en 71 s con persistencia de redes y autostart). Fallos reales encontrados y corregidos:
  - El formulario de redes usa `libvirt` por defecto (funciona en ZimaOS sin `NET_ADMIN`), ofrece `macvlan` de Incus en modo Directo sin campos de IP del host, cambia a Linux al elegir bridge directo Linux y filtra redes seleccionables según el invitado (`guestNetworks`), sin preseleccionar macvlan para KVM.
  - El inventario ya no duplica redes libvirt con sus puentes Linux, clasifica las L2 sin IP como `isolated`, elige IPv4 (no IPv6) en bloques `<ip>` duales de libvirt y limpia `Protected` en redes libvirt creadas por WebKVM para que Borrar/Detener funcionen.
  - El ciclo de vida de NICs Incus (`CreateDomain`, `CloneDomain`, adjuntar/actualizar, restauración `ImportDomain`) soporta referencias `network` gestionadas y macvlan de forma nativa, y el inventario prioriza `network` sobre `parent`.
  - `RestoreAsVM` acepta pools de contenedores para copias Incus (validando el archivo real tras descifrar, eligiendo pool de contenedor si se omite y dando error claro si no coincide con el pool) y `Backup.svelte` ofrece pools de contenedores.
  - El catálogo LXC se construye desde `images.json` de simplestreams con `aliases` y `ftype` reales: sin refs inventadas (`images:gentoo`), sin FreeBSD/NetBSD de VM ofrecidos como LXC, imágenes locales por fingerprint/alias local resueltos en caché local, e imágenes inválidas devuelven HTTP 400 sin instancias huérfanas.
  - La consola interactiva Incus ya no se queda a 0 bytes en BusyBox/Alpine: usa `/bin/sh` si falta `bash`, reenvía `stderr` y cierra los pipes al terminar el exec. Los leases DHCP de redes libvirt se sirven desde libvirt (`GetDHCPLeases`) en vez de 404.

- **Redes nativas y puentes de capa 2**: WebKVM descubre y ofrece las redes nativas del host en lugar de imponer un único modelo de puente Linux con capa 3. Los puentes Linux del host se listan según su estado real como puente (cualquier nombre válido, también `br-lan`; solo se excluyen los de Docker, `docker0` y `br-<12hex>`), junto con las redes virtuales de libvirt y las interfaces físicas/bond para NICs KVM `direct`/macvtap, y los puentes gestionados/no gestionados y redes `macvlan` de Incus. KVM elige el XML nativo según la selección (`bridge`, `network` o `direct`) y conserva interfaces `direct` existentes como `28535b7e`; Incus conecta puentes o macvlan de forma nativa. Las redes descubiertas que WebKVM no creó se marcan como externas/protegidas: se listan y usan, pero nunca se editan, inician, detienen ni borran desde el panel. Al crear una red se puede delegar en un puente Linux del host (incluidos puentes L2 puros sin IP/DHCP/NAT del host), en una red libvirt o en una red Incus; las creadas por WebKVM admiten los campos soportados por cada backend. Los puentes `nat`/`isolated` existentes (`vmbr1..5`, `br1..5`) mantienen su comportamiento y desaparece el filtro de ZimaOS que solo dejaba `virbr0`.
- **Consola serie de VM estable (frames binarios y ciclo de vida limpio de stream)**: `SerialProxy` (`backend/internal/api/console_serial.go`) enviaba los bytes crudos de `stream.Recv` de libvirt como `TextMessage` de WebSocket, lo que hacía que los navegadores y clientes WS estándar cerraran con código `1007` (`invalid UTF-8`) ante bytes de arranque/BIOS no UTF-8 o caracteres UTF-8 multibyte cortados entre dos `Recv`. Ahora envía `BinaryMessage` (igual que el PTY del host y VNC; xterm decodifica incrementalmente con `Uint8Array`). También se corrige la vida del stream y los lectores: un único goroutine lector del WebSocket para toda la conexión (antes uno por cada re-adquisición, dejando varios `ws.ReadMessage` concurrentes tras un reinicio de invitado) y propiedad por intento con **un solo `Finish()` y un solo `Free()`** llamados desde un único goroutine (antes tres `Finish()` concurrentes sobre la variable `stream` externa compartida, lo que corrompía el socket libvirt `mode=direct` con `client socket is closed`). Tests unitarios cubren bytes no UTF-8 partidos como binario y reconexión tras corte de stream (`Finish`/`Free` exactamente una vez cada uno, pulsaciones en orden solo al stream nuevo). Verificado en vivo en el laboratorio ZimaOS con un invitado KVM Alpine 3.24: bytes no UTF-8 enviados a `/dev/ttyS0` ya no cortan el WS, 8 sesiones rápidas seguidas dejan libvirt sano y tanto el reinicio suave del invitado (`reboot -f`) como el ciclo completo de apagado/encendido (`forceoff`+`start`) — comprobados con **`boot_id` del kernel** — siguen funcionando en el **mismo WebSocket** (con el banner `session resumed` en el ciclo de apagado).
- **Códigos HTTP y validación en passthrough USB**: `POST`/`DELETE` `/api/vms/{id}/usb...` validan IDs hexadecimales (1–4 dígitos hex con `0x` opcional) devolviendo `400` ante entrada inválida en vez de `500` de libvirt, `404` si el USB no está en el host (adjuntado en caliente) o no está adjunto (desadjuntar), y `409` si ya está adjuntado. Verificado en vivo en un invitado KVM Alpine: el adjuntado en caliente creó un segundo USB (`info usb` con `hostdev0` en puerto 2, y en `/sys/bus/usb/devices` del invitado tanto `1-1` tablet virtual como `1-2` tablet pasada del host), adjuntar/desadjuntar mezclando prefijos (`0x`/`0X`/sin prefijo) devuelve 200/200, el `<hostdev>` persiste tras `forceoff`/`start` del invitado, desadjuntar lo retira del XML activo y persistente y un USB inexistente en la configuración hace fallar `start` limpio dejando la VM apagada (`shutoff`) y recuperándose al desadjuntarlo. También se verificó el failover automático de slots en GRUB de ZimaOS (`ORDER="B A"` con `B_TRY=3` salta el slot B agotado y arranca A), la supervivencia a arranque en frío de la configuración de laboratorio + sysext Incus (68 s a API sana, sysext auto-fusionado, 0 unidades fallidas, AppArmor activo) y `shellcheck` 0.11.0 sin incidencias en los scripts de ZimaOS/empaquetado. `STABLE_VERSION` oficial reconsultado hoy en vivo sigue en `1.8.1`.
- **Red Incus duplicada devuelve HTTP 409 en vez de 500**: `IncusBackend.CreateNetwork` (rutas de puente y macvlan) ahora envuelve `compute.ErrNetworkExists` con `%w`, de modo que `POST /api/networks` con un nombre Incus ya existente responde `409 Conflict` (igual que las redes libvirt) en lugar de un `500` genérico. Test unitario añadido y verificado en vivo bajo carga.
- **Prueba de estrés sostenido en ZimaOS superada**: 180 s de carga continua de CPU y disco dentro de contenedores combinada con churn concurrente contra la API real de WebKVM en ZimaOS 1.8.1 con AppArmor activo: **78** ciclos LXC completos (crear, arrancar, job de snapshot, parar, borrar con discos), **78** jobs de snapshot, **26** jobs de clon (también arrancados, parados y borrados), **76** redes puente Incus L2 puras creadas/listadas/borradas, **26/26** redes duplicadas devolviendo 409 y **30/30** borrados de redes externas protegidas devolviendo 403. Cero errores de API, cero fallos de `/api/health`, cero `job_failed` o pánicos en los logs del servidor, cero OOM, cero unidades systemd fallidas y cero restos huérfanos (contenedores, redes, directorios de pool y perfiles AppArmor idénticos al estado inicial; RAM disponible siempre por encima de 1,61 GB y disco libre en `/DATA` estable).
- **Corrección de IDs hexadecimales en passthrough USB**: `usbHostdevXML` ahora normaliza los IDs de fabricante/producto con `normalizeUSBID` (hex con prefijo `0x`). Antes un ID sin prefijo como `0627` se escribía tal cual en libvirt, que interpreta los atributos `id` en base 0 (`strtoul`) y lo leía en octal (`0x0197`), haciendo fallar el adjuntado en dispositivos como QEMU Tablet (`0627:0001`). Verificado en vivo en el laboratorio ZimaOS: adjuntar, desadjuntar e inventario `usb_devices` correctos, más test unitario.
- **Compatibilidad del sysext ZimaOS entre versiones de kernel (`6.12.25` y `6.18.9`)**: la extensión Incus (`webkvm_incus.raw`, ~34 MB) se comprime ahora con **SquashFS `gzip`** y empaqueta **`apparmor_parser` 5.0.2** (llamado por ruta absoluta desde `prepare.sh` y primero en el `PATH` del servicio para que `incusd` también lo use). Corrige dos bloqueos encontrados al arrancar un bundle oficial firmado de **ZimaOS 1.5.4** (kernel `6.12.25`, frente a `6.18.9` en 1.6.2–2.0): el kernel `6.12.25` no monta SquashFS ni `zstd` ni `xz` (fallo de metadatos de `systemd-sysext`; `xz` rechazado por el kernel), y el `apparmor_parser` 3.1.7 de ZimaOS `1.5.4` rechaza la sintaxis de los perfiles de Incus 6.0.5 (`userns,`, `signal (receive),`). También se corrigió `build-sysext.sh` para escribir las unidades en `$STAGE/usr/lib/systemd/system/` en vez de en el `/etc` del equipo que compila, y `test-incus-sysext.sh` vigila paridad de unidades, destino en `$STAGE`, parser empaquetado y `-comp gzip`. Ciclo RAUC A→B→A real entre **kernels distintos** (`6.18.9` en slot A `1.8.1` ↔ `6.12.25` en slot B `1.5.4`, bundle firmado con firma verificada): WebKVM sana en **68 s** en ambos sentidos, redes KVM/libvirt e Incus preservadas y, con el `.raw` reconstruido, ambos kernels fusionan `webkvm_incus`, tienen Incus/LXCFS/Docker activos y AppArmor `Y` con procesos de contenedor realmente en `(enforce)` (0 unidades fallidas en `1.8.1`), superando crear/arrancar/ejecutar/parar-forzar/borrar contenedores con AppArmor activo.
- **Unificación de unidades del sysext Incus y comportamiento RAUC A/B medido en ZimaOS**: `build-sysext.sh` e `install-incus-sysext.sh` ahora publican unidades idénticas byte a byte (`Requires=systemd-sysext.service`, `Before=docker.service`, `ConditionPathExists=...`), y `validated/webkvm_incus.raw` junto a su `SHA256SUMS` se reconstruyó y validó en vivo en ZimaOS con AppArmor en `enforce` (`incus exec` OK). `test-incus-sysext.sh` verifica que scripts e imagen precompilada no diverjan y que el SHA-256 sea correcto. Probado en ZimaOS 1.8.1 el ciclo RAUC A→B(1.8.0)→A(1.8.1) con bundles oficiales firmados: kernel y rootfs sí son por slot y WebKVM/Incus/sysext/redes/contenedores sobreviven (recuperación en 71–82 s); `/DATA` y `/boot` (GRUB/`grub.cfg`/`cmdline.txt`) son compartidos y NO se revierten, y archivos personalizados de `/etc` pueden pasar de vuelta a A tras reiniciarse el historial de generaciones en la migración de `/etc` del primer arranque de B. Límites medidos del script OTA oficial: descarga un bundle de 1,65 GB en tmpfs `/tmp` (1,62 GB en equipos con 3,1 GiB RAM — menor que el bundle) en dos ventanas de 5 minutos; el canal `stable` ofrece actualmente 1.8.1. También se verificó actualización cruzada firmada 1.8.1 → alpha 2.0.0-alpha99 desde el mirror OSS (bundle de 1,84 GB) y rollback a 1.8.1 (69 s) con AppArmor enforce, sysext Incus y todas las redes funcionando (ambas usan kernel 6.18.9).

## [0.1.24] — 2026-12-26

- **Estado de sincronización de cuentas**: la página de Usuarios muestra el estado por nodo (sincronizado, pendiente, conflicto o actualización requerida), con `GET /api/users/sync/status` y `webkvm-cli users sync-status`. Los nodos que responden HTTP 405 al endpoint de sincronización aparecen como pendientes de actualizar mientras los cambios locales permanecen en cola y se reintentan automáticamente.
- **Compatibilidad con ZimaOS y perfil opcional de Incus vía `systemd-sysext`**: el modo `WEBKVM_ZIMAOS=1` autodetecta el firmware UEFI EDK2 dividido de ZimaOS (`/usr/share/qemu/edk2-x86_64-code.fd` + `/usr/share/qemu/edk2-i386-vars.fd`), expone solo el puente protegido `virbr0`, desactiva la gestión de `nftables` del anfitrión (`fwMgr = nil`, sin `KeepNetworks`, `WatchAddresses` ni reaplicado tras arrancar VMs), convive con ZVM nativo (preserva los metadatos XML `x-casaos`) e incluye el perfil Compose CasaOS/ZimaOS v2 (`packaging/zimaos/docker-compose.yml`). Añade el instalador oficial fijado de ZimaOS 1.8.1 en la tienda (solo admin, verificación SHA-256, disco en blanco separado y aviso sobre la colisión de `192.168.122.0/24` en instalaciones anidadas). Incluye además `packaging/zimaos/build-sysext.sh` e `install-incus-sysext.sh` para ejecutar Incus 6.0.5 + LXCFS mediante `systemd-sysext` (`ID=_any`) con autorreparación de `/etc/subuid`, `/etc/subgid` y AppArmor frente a actualizaciones RAUC A/B.
- **Correcciones en la tienda de aplicaciones (19/19 verificadas en Incus LXC)**: permisos de Docker dentro de Incus mediante `crun` donde está soportado y el `runc` predeterminado de Docker en ZimaOS 1.8.1 (cuyo kernel 6.18.9 puede bloquear `crun` en `namespace_unlock`), dependencias y configuración (`wget`, ruta de token en Gitea, puerto/configuración de AdGuard, compatibilidad de Moodle/Odoo con Ubuntu 24.04, WireGuard Easy sin NAT IPv6, permisos/URL de webhooks en n8n y su imagen oficial fijada de GHCR; Uptime Kuma y Vaultwarden usan sus espejos oficiales de GHCR; Stirling-PDF usa su imagen oficial de GHCR y exige login con una contraseña inicial generada; las contraseñas de los Compose se exportan para no quedar vacías silenciosamente) y comprobación HTTP tras instalar. Beszel instala su hub funcional; los agentes se emparejan desde **Add System** con su KEY/TOKEN real, en vez de arrancar un agente sin claves en reinicio continuo. Además se distinguen los HTTP 409 al revertir instantáneas solo de disco con la VM encendida (`shut it off first`) frente a `disk-snapshot` externas.
- **Protección contra borrado y caducidad**: una instancia se puede proteger contra el borrado, también en los borrados en bloque y en otros nodos. También admite una fecha de caducidad: se avisa 24 horas antes, después se apaga (a la fuerza a los 5 minutos si no responde) y no puede arrancar hasta cambiar la fecha. No se borra nada. En la interfaz, la API y `webkvm-cli vms protect|unprotect|expire`.
- **Copias cifradas**: los destinos locales, NFS/SMB, SFTP y S3 pueden cifrar los archivos con una frase (AES-256-GCM, clave derivada con scrypt). La restauración y la verificación descifran solas, las frases anteriores siguen abriendo los archivos antiguos y `webkvm-cli backup decrypt` recupera uno sin servidor. **Sin la frase, los archivos no se pueden recuperar.**
- **Recuperar ficheros sueltos**: *Explorar ficheros* abre la copia de una instancia y descarga un fichero o una carpeta sin restaurarla. Las copias de VM necesitan `guestfish` en el servidor; los discos se leen dentro de su entorno aislado y el host nunca los monta. Los discos que el invitado no monta por sí mismo salen en su propia carpeta.
- **Tokens de API con alcance limitado**: `read`, `metrics`, `power`, `vms` y `backup`. Un token limitado nunca llega a consolas, órdenes en el invitado, exportación de discos, restauraciones, usuarios, tokens ni ajustes, y se rechaza toda ruta que ningún alcance nombre. Las versiones anteriores a la 0.1.24 rechazan estos tokens, porque ignorarían el límite.
- **Avisos del clúster**: caída o vuelta de un nodo, pérdida de quórum, fencing, conmutación, una carga que no arranca y problemas de DRBD llegan a los canales de notificación con el módulo Cluster/HA activo.
- **Envío de la auditoría a syslog** (`audit.syslog_url`, RFC 5424 por UDP, TCP o TLS): las entradas guardadas durante una caída del colector se envían cuando vuelve, y con TCP y TLS se espera a que el colector las confirme. La página de Auditoría muestra el estado.
- **Preflight de CPU en migración**: `POST /api/vms/{id}/migrate/preflight` y el diálogo de migración comprueban la compatibilidad de CPU antes de una migración en vivo y explican cuándo hay que apagar la VM y migrar en frío.
- **Alcance de verificación de copias**: la verificación automática de restauración identifica ahora las copias nativas de contenedores Incus y las registra como `unsupported` con un mensaje claro en vez de fallar por la ruta de archivos privilegiados; la verificación de KVM no cambia.
- **Integridad de cadenas de copia y aislamiento de restauración**: las copias KVM archivan la imagen base raíz cacheada de la cadena de *backing* (los discos independientes ya no se duplican como `_base`) y la restauración rehace las cadenas de instantáneas/base con formato de respaldo qcow2 explícito; las importaciones fallidas y la verificación automática eliminan las capas base/instantánea extraídas. Restaurar como VM y la verificación automática reescriben las NIC conectadas a puente hacia la red elegida, manteniendo la verificación en el puente aislado `webkvm-verify`.
- **Binario multiplataforma y paquetes nativos**: el binario del servidor enlaza libvirt con `libvirt_dlopen`, así que un único build amd64 funciona en Ubuntu 24.04 (libvirt 10.0), Debian 13, Fedora 44 y Arch sin exigir versiones de símbolos más nuevas. Se corrigió la unidad systemd compartida para instalaciones nativas nuevas sin `/opt/webkvm`, se actualizaron los nombres de dependencias del RPM de Fedora (`qemu-kvm-core`, `libvirt-daemon-driver-qemu`, `iptables-nft`), se incluyeron los agentes OCF y el post-install en el tarball y se completó el PKGBUILD de referencia de Arch (post-install, actualizador, ayuda de red y checksum). Verificados instalador standalone y paquetes `.deb`/`.rpm`/PKGBUILD en Ubuntu 24.04, Debian 13, Fedora 44 y Arch, con ciclo de vida KVM (crear/arrancar/parar/borrar) y cableado de puente.
- **Endurecimiento de seguridad y ciclo de vida**:
  - Rechazo de contraseñas de baja entropía o repetidas (p. ej. `aaaaaaaaaaaaaaaa`, `1111111111111111`, `passwordpassword`, `1234123412341234`) incluso con 16+ caracteres, manteniendo válidas las frases de paso variadas.
  - Comprobaciones fail-closed de cuota y ACL de pool en `CreateDisk` y `ResizeDomainDisk` para no-admin ante VMs huérfanas o errores al consultar el dueño.
  - Asignación de `OwnerID` al crear VMs en nodos libvirt remotos y unificación de aliases `disks`, `delete_disks` y `deleteDisks` para `true` y `1`.
  - Arrancar y reanudar VMs tiene un límite de `60s` y un arranque colgado ya no bloquea los demás. El error indica si la petición llegó al hipervisor, una petición dada por no enviada nunca se ejecuta después y las cuotas cuentan los arranques en curso.
  - Las consolas, la terminal del host y el flujo de eventos se cierran en segundos al degradar, desactivar, revocar o borrar una cuenta. La interfaz adopta el nuevo rol sin recargar.
  - Aviso en log si `server.trusted_cidrs` contiene un CIDR `/0` (`0.0.0.0/0`, `::/0`).
  - Saneado de `X-Request-ID` (1–64 bytes ASCII imprimibles sin espacios ni controles), validación de nombres de snapshot (`^[A-Za-z0-9_][A-Za-z0-9._-]{0,63}$`), relleno de `creation_time` en el resultado del job de snapshot, HTTP `409` limpio en lugar de `500` crudo al revertir un snapshot de solo disco, validación de `type` en snippets cloud-init (`user-data`, `meta-data`, `network-config`) y `encodeURIComponent(vmId)` en las URLs `/console/`.
  - Protección en `webkvm-update` contra downgrades silenciosos salvo con `--allow-downgrade`.
  - Se rechaza una VM en otro nodo que pida más RAM de la que tiene, como ya se hacía en el host local.
  - La extensión Incus para ZimaOS exige el SHA-256 publicado antes de activarse, comprueba la copia temporal de root para cerrar la carrera copia/instalación y detiene `incusd` si el perfil AppArmor obligatorio no carga.
  - El nesting de Incus requiere una opción explícita en cada despliegue de la tienda, las contraseñas iniciales usan `crypto.getRandomValues` y todas las apps instalan Docker desde su repositorio APT firmado en vez de ejecutar un script remoto como root con `curl | sh`.
- **Correcciones: copias de seguridad**
  - **Las copias programadas nunca se ejecutaban solas**, en ninguna versión anterior: la programación se guardaba y *Ejecutar ahora* funcionaba, pero al llegar la hora no pasaba nada. Ahora se ejecutan, y se avisa de la que no pueda empezar. **Empezarán a hacerse solas después de actualizar: revisa la hora, el espacio y la retención de cada programación.**
  - **Un NAS lento paraba el panel entero** hasta varios minutos durante una copia, un movimiento de disco, una subida o una importación hacia NFS o SMB, y uno apagado lo paraba hasta que volvía. Ahora el panel sigue funcionando, y una copia hacia un NAS que deja de responder termina con un error a los pocos minutos. Los destinos NFS usan la opción de montaje `soft` desde la siguiente vez que se monten.
  - **Las copias de VM encendidas mezclaban bloques de momentos distintos** si el invitado seguía escribiendo, y fallaban a los 30 segundos si tenía el agente. Ahora QEMU hace junto a los discos una copia de un único instante y el invitado solo se congela mientras empieza. Hace falta espacio libre donde están los discos. Las instantáneas con memoria no se pueden copiar con la VM encendida; el trabajo nombra las que deja fuera. Si una VM arranca, se para o pierde una instantánea mientras se copia, se copia de nuevo.
  - **A las copias de una VM creada desde imagen cloud y con instantáneas les faltaba su propio disco**, igual que a las de los clones enlazados. Al restaurar uno de esos archivos se avisa de la capa que falta. **Haz una copia nueva de esas VM después de actualizar.**
  - **Las instantáneas se perdían al restaurar**, sin avisar. Ahora vuelven, se puede revertir a ellas y el trabajo dice cuáles no se han podido recuperar.
  - **Los trabajos largos se cortaban**: copias, restauraciones, exportaciones, descargas y migraciones a los 30 minutos, y la restauración de archivos de más de 100 GiB, o de más de 500 GiB una vez extraídos.
  - Una copia incremental ya no se da por buena si la VM se detiene a la mitad, y las VM apagadas se copian enteras en vez de hacer fallar la ejecución.
  - **Una copia interrumpida dejaba un archivo a medias que aparecía como copia**, y con SFTP o S3 sus ficheros temporales se quedaban en el servidor para siempre. Ahora los archivos sin terminar tienen otro nombre y se limpian.
  - **Cambiar el servidor, la carpeta o la contraseña de un destino NFS o SMB no hacía nada**: seguía montado el recurso anterior. Ahora se monta el nuevo y, si falla, se queda el anterior.
  - *Probar* un destino NFS o SMB solo miraba la carpeta local. Ahora monta el recurso y escribe en él. Probar un destino guardado ya no vuelve a pedir la contraseña.
  - Un recurso sin montar aparecía como un destino sin copias, y al reconciliarlo se perdían sus registros. Ahora se vuelve a montar si se puede, o se avisa.
  - Borrar un destino durante una copia o una restauración la estropeaba. Ahora se rechaza, y se puede borrar uno cuyo servidor ya no existe.
  - **Una instancia que fallaba paraba la ejecución entera.** Ahora se copian las demás y la ejecución termina *con errores*, con el nombre de la que falló; lo copiado se puede restaurar.
  - **Al borrar una instancia elegida en un destino, ese destino dejaba de copiar todas las demás.** Ahora, al borrarla en el panel sale también de sus destinos. Si desaparece por otra vía, se copian las demás y el trabajo termina *con errores* diciendo cuál falta; el editor del destino la muestra para que la quites.
  - Una programación creada como desactivada se guardaba activada.
  - Un segundo destino o pool SMB en la misma ruta sustituía al primero y lo desmontaba.
  - Una copia que esperaba su turno usaba el destino como estaba antes de editarlo, y la retención usaba la regla de cuando empezó la copia.
  - **Restaurar como VM desde Proxmox Backup Server fallaba** si el nombre nuevo no era el archivado. Cuando una ejecución tiene varias instancias, el diálogo pregunta cuál. Los errores incluyen el motivo que da su cliente.
  - **Una copia de VM hecha en Ubuntu no se podía restaurar en Debian, Fedora ni Arch**, y una VM con UEFI de otra distribución no se podía restaurar en Fedora.
  - Las copias y exportaciones de VM con UEFI guardan los ajustes del firmware, como qué arrancar. No llevan el contenido del TPM, y la restauración lo avisa: un disco cifrado con BitLocker pide su clave de recuperación.
- **Correcciones: discos y almacenamiento**
  - **Arrancar una VM mientras se movían sus discos perdía lo que escribía**, y mover el almacenamiento de una VM con instantáneas las rompía. Ahora el arranque se rechaza hasta que termina el movimiento, y una VM con instantáneas no se mueve.
  - Algunas VM no volvían a arrancar tras mover sus discos: su definición seguía apuntando a los ficheros anteriores.
  - **Desmontar un disco en uso respondía que sí, y al limpiarlo después se borraba con sus VM en marcha.** Se rechaza desmontar, limpiar, formatear o usar para RAID, LVM o ZFS un disco que algo esté usando, y se nombran las VM. Además, *Desmontar* no hacía nada en un disco libre.
  - **Borrar un pool que ocupaba un disco desmontaba el disco entero**, y un pool cuya carpeta ya no existía no se podía borrar.
  - **Las subidas de más de 60 segundos se cortaban** desde la v0.1.19.
  - **Exportar una VM creada desde imagen cloud, o con instantáneas, descargaba un archivo sin su sistema**, y los discos en dispositivos de bloque se dejaban fuera sin avisar. El disco va ahora completo, y una exportación que falla ya no parece una descarga terminada.
  - Se rechaza un disco importado que depende de una imagen ajena a su archivo. Podía leer el disco de otra VM del mismo pool.
  - Los discos sin datos SMART, como los virtuales, se daban por averiados; un disco averiado enviaba dos avisos.
- **Correcciones: almacenamiento en otras máquinas (NFS, SMB, iSCSI)**
  - **Con el servidor de un pool o de un destino de copias apagado, el panel se quedaba bloqueado y WebKVM no volvía a arrancar.** Ahora las listas responden en segundos y marcan lo que no está disponible, y lo que necesita ese almacenamiento se rechaza explicando por qué. Si el host arranca con el servidor de un pool NFS apagado, libvirt contesta a los pocos segundos, no a los 3 minutos; si el servidor está en otra red que descarta los paquetes, sigue esperando. Las VMs que se quedaron sin arrancar arrancan cuando vuelve el servidor, también si vuelve enseguida.
  - Forzar el apagado de una VM cuyo NAS no contestaba dejaba a libvirt esperándolo, y no se podía gestionar ninguna VM. Ahora parar, suspender o borrar esa VM se rechaza explicando por qué, y la guía de uso dice cómo hacerlo si el NAS no va a volver.
  - Cambiar la contraseña de un pool iSCSI hacía que dejara de arrancar con el host.
  - Los pools vuelven solos cuando vuelve su servidor, con un aviso en ambos casos. Las VMs que arrancan con el host y no pudieron por ese motivo arrancan entonces.
  - La carpeta compartida de un destino de copias ya no retrasa el arranque del host.
  - **Las VMs en un pool SMB sin contraseña no arrancaban nunca**: solo root podía escribir en él. Los pools existentes cambian la próxima vez que se inicien.
  - Cambiar el usuario o la contraseña de un pool SMB fallaba siempre. Si el recurso no acepta los nuevos, se quedan los anteriores.
  - Los pools iSCSI se podían crear, pero no usar. Ya se pueden ver sus discos, conectarlos y usarlos en una VM nueva. Se crean y se borran en su servidor; las instantáneas, los clones y las copias de estos discos no están soportados, y se avisa.
  - Se puede borrar un pool cuyo servidor ya no existe. Borrar una VM con sus discos se rechaza mientras su almacenamiento no esté disponible, en lugar de dejar los discos sin borrar.
  - Dos pools sobre la misma carpeta o recurso se rechazan con un mensaje claro.
- **El instalador no crea ninguna red por su cuenta, y pregunta más**: solo con `--network=`, `NETWORK_MODE` o su menú, donde lo normal es *ninguna*. Los paquetes `.deb` y `.rpm` tampoco crean ninguna, ni la de Incus. El instalador también deja parada la red `default` (`virbr0`) que trae libvirt, salvo que ya estuviera. Pregunta el puerto, HTTPS, la primera contraseña, los contenedores y las redes, enseña lo que va a hacer y espera un sí; `--yes` instala sin preguntas. Toda la salida queda en `/var/log/webkvm-install.log`. El asistente de instancias avisa si todavía no hay ninguna red.
- **OpenMediaVault**: el instalador y el panel lo detectan y no crean nunca `vmbr0` ni `br0` en sus tarjetas, aunque se pida. Usan el puente que haya, o dan los pasos para crearlo en su web.
- **Correcciones: redes**
  - **Crear `vmbr0` podía dejar el host sin red, o sin sus otras tarjetas.** Con netplan se apartaba el fichero entero, aunque tuviera otras tarjetas. En Debian con `/etc/network/interfaces`, la tarjeta tenía una segunda dirección al reiniciar. Con systemd-networkd y un fichero para todas las tarjetas, la tarjeta no entraba en el puente. En imágenes de nube con NetworkManager (Fedora), la tarjeta cambiaba de nombre al reiniciar y el puente la perdía. Ahora las otras tarjetas, las direcciones extra, las rutas, los dominios de búsqueda DNS y la dirección MAC se conservan, la tarjeta se busca por su dirección, y todo vuelve a quedar como estaba si el router no responde. Una tarjeta WiFi se rechaza. `setup-network.sh --bridge` necesita `--apply`; `--direct-bridge` y `setup-bridge.sh` desaparecen.
  - Las instancias de `vmbr1` y de otras redes privadas no recibían dirección en hosts con SELinux, ni tenían salida en hosts con Docker, ufw o firewalld.
  - **Las redes creadas en el panel se perdían al reiniciar el host**, y *Iniciar al arrancar* no hacía nada. Ahora vuelven, antes de que arranquen las VMs. **Las que ya se hayan perdido hay que crearlas otra vez.** Una tarjeta se encuentra aunque cambie de nombre. Una red directa que se quedó con la dirección del host no vuelve sola: iníciala desde el panel, o configura el puente en la red del host.
  - **Una red directa sobre la única tarjeta de red dejaba el host sin Internet**, porque se perdía su ruta por defecto.
  - **El cortafuegos podía cerrar el panel y SSH a la red local** si se aplicaba mientras el host estaba un momento sin dirección. Ahora sigue los cambios de dirección.
  - Arrancar una VM o cambiar el cortafuegos quitaba los bloqueos de la protección de SSH.
  - Las VMs que arrancan con el host se quedaban apagadas si usaban una red que aparece más tarde, como las de Incus o Docker.
  - Se rechaza una etiqueta VLAN en una red que no las tiene en cuenta; la VM parecía aislada y no lo estaba.
  - Añadir una tarjeta de red a un contenedor tardaba un minuto en redes sin DHCP.
  - Los puentes internos de libvirt, Incus y Docker, como `virbr0`, aparecían como redes que se podían elegir.
  - En un host sin redes, el formulario propone primero una red privada con salida, que funciona con cualquier tarjeta.
- **Correcciones: instalación**
  - **En Fedora, y en otras con un demonio de libvirt por controlador, cada reinicio de WebKVM cambiaba los demonios de libvirt**, también con VMs en marcha, porque el paquete activaba dos modelos incompatibles entre sí. Ahora usa el de la distribución. Si instalaste en Arch con el script, vuelve a ejecutar el instalador después de actualizar.
  - En Fedora y Arch, las VMs se suspendían o se cortaban al apagar el host. Ahora se les pide que se apaguen, si no habías configurado `libvirt-guests` tú.
  - **`apt purge webkvm` y `uninstall.sh` con `PURGE_DATA=1` borraban los ficheros de un NAS montado dentro de `/opt/webkvm`.** Ahora no se borra nada mientras haya algo montado ahí. Además, `apt purge` borraba los discos de las VMs y las copias locales sin avisar; ahora solo borra la configuración, los usuarios, las claves y los registros.
  - En Fedora, una instalación nueva con `dnf` dejaba Incus sin pool de almacenamiento, porque se preparaba antes de instalarse. Si es tu caso, crea un pool para contenedores en Almacenamiento.
  - `uninstall.sh` con `PURGE_NETWORKS=1` quitaba cualquier puente llamado `br0`, también uno que no hubiera creado WebKVM. Ahora quita las redes de WebKVM y sus reglas de firewall, y nunca el puente que tiene la dirección del host.
  - En una máquina recién creada, el instalador fallaba porque el sistema todavía se estaba actualizando. Ahora espera.
  - Instalar otra vez conserva el certificado, tanto el que hizo WebKVM como el tuyo.
  - Los paquetes `.deb` y `.rpm` dejan los contenedores activados si Incus está instalado, como ya hacía el instalador.
  - Docker: las carpetas de red de pools y destinos montadas en el host se ven dentro del contenedor (`rslave`). Usa el nuevo `docker-compose.yml`.
- **Correcciones: máquinas virtuales**
  - **Un clon de una VM con UEFI usaba los ajustes de firmware de su origen**, en el mismo fichero: no podían estar encendidos a la vez, y borrar uno dejaba al otro sin ellos. Los clones que ya existen reciben los suyos la próxima vez que arranquen.
  - **Cambiar el firmware o Secure Boot de una VM respondía bien y no cambiaba nada.** Ahora funciona, con la VM apagada. Además, Secure Boot comprueba lo que arranca, porque lleva las claves de Microsoft (en Arch no, porque su firmware viene sin ellas). **Las VM que ya lo tenían activado están sin claves: desactívalo y actívalo otra vez.**
  - **Encender una VM dañaba sus clones enlazados.** No se puede arrancar mientras existan, y una VM que arranca con el host o con el clúster no puede ser el origen de uno. **Después de actualizar, busca clones enlazados de VM que uses y haz clones completos de ellos antes de borrarlos.**
  - **Las instantáneas automáticas nunca se borraban**, fuera cual fuera el número a conservar: se rechazaba borrar cualquiera que tuviera otras más recientes. Ahora se puede y las recientes se conservan, salvo que dependa de ella un clon enlazado u otra rama. **Tras actualizar, la siguiente instantánea automática elimina las sobrantes.**
  - **Después de volver a una instantánea, no se podía borrar si otra VM tenía el mismo ISO en su lector.** Ahora, al volver, los lectores de CD se quedan como estaban. Las VM donde ya había pasado se arreglan al borrar la instantánea.
  - Borrar una instantánea hecha con la VM encendida, sobre otra hecha con la VM apagada, fallaba con un error interno de libvirt. Ahora el mensaje dice cuál hay que borrar antes.
  - Una VM cuyo QEMU deja de contestar (congelado o sin almacenamiento) ya no bloquea la lista de instancias ni las métricas de las demás.
  - Listar instancias bloqueaba sus discos un instante, y una VM arrancada justo entonces fallaba con `Failed to get "write" lock`.
  - El tiempo activo de una VM (página y `webkvm_vm_uptime_seconds`) era el tiempo de CPU consumido. Ahora es el tiempo desde que se arrancó; las VM de otro nodo no muestran ninguno.
  - Crear o clonar un contenedor fallaba si su imagen tardaba más de 90 segundos.
  - Borrar un grupo que tiene volúmenes, o darle el nombre de otro, se rechaza en lugar de dejar discos sin propietario.
  - Varias VMs pueden usar la misma ISO, y se puede expulsar un CD en una VM de otro nodo.
  - Cancelar una migración ya no deja el trabajo esperando, y forzar el apagado de una VM que está arrancando termina el arranque con un mensaje claro.
  - Varias acciones sobre algo que no existe, está repetido o en otro estado respondían con un error interno; ahora dicen qué ocurre (404, 409 o 400).
  - El clonado en lote ignoraba la opción de arrancar los clones, y ya no hace clones enlazados si no se le piden.
  - Borrar un grupo eliminaba el propietario, las etiquetas y la marca de plantilla de sus instancias.
  - El límite de RAM del host se aplica también al editar una VM, y el instalador acepta las máquinas que se venden como de 2 GB.
  - La API rechaza al momento clonar una VM encendida, en vez de aceptar la tarea y fallar después.
- **Correcciones: migración entre nodos**
  - **Migrar copiando los discos sobrescribía un disco del destino que tuviera la misma ruta**, aunque fuera de otra VM. Ahora se rechaza y se dice cuál es.
  - **Una VM creada desde imagen cloud en almacenamiento compartido no arrancaba en el otro nodo**, porque su disco dependía de una imagen que solo tenía el primero. Al migrarla se copia esa parte en el disco. Los discos nuevos en un NAS ya nacen completos.
  - Si el destino no tiene la red de la VM, se avisa antes de empezar. Una VM apagada se movía igual y luego no arrancaba.
  - El CD de cloud-init, y con la VM apagada también los ajustes de UEFI y el TPM, van con ella. Antes se quedaban en el primer nodo.
  - Al terminar una migración que copia los discos se borran los del origen, salvo que otra VM los use. Una migración que falla ya no deja restos en el destino.
  - Migrar como compartido un disco que no lo está responde con un mensaje claro.
- **Correcciones: clúster y HA**
  - **El HA de una VM no se podía activar si su volumen DRBD estaba en menos nodos que el clúster**, lo normal con tres nodos y dos copias. Ahora solo se usan los nodos con copia.
  - **Quitar un nodo no veía que guardaba la otra copia DRBD** con la versión que traen Debian y Ubuntu (8.4). Ahora se rechaza si quedarían menos de dos. Los avisos y las órdenes de reparación también sirven para esa versión.
  - Los agentes que usa Pacemaker solo venían en los paquetes. Ahora WebKVM los instala siempre, y la [guía de HA](docs/runbooks/HA-CLUSTER.es.md) explica cómo poner el panel en HA.
  - Un nodo cuya dirección cambió no se podía volver a unir, y no se decía por qué. El asistente avisa de las direcciones que da el router.
  - Un clúster sano podía aparecer como degradado después de reducir las copias de un recurso.
  - El motivo por el que una VM no puede tener HA nombra ahora el CD y la imagen base que están en un solo nodo.
- **Correcciones: interfaz**
  - **Los diálogos perdían lo elegido o escrito cuando la página se refrescaba**, cada pocos segundos: crear desde plantilla, importar, mover y migrar. En *Inicializar disco*, el disco elegido podía volver a ser el primero de la lista. También se borraba el mensaje de error de una migración fallida.
  - Al elegir un disco que ya tiene datos en *Inicializar disco*, se propone montarlo, no formatearlo.
  - Con el panel en HA, el diálogo de migración ofrecía como destino el propio nodo.
- **Correcciones: cloud-init y primer arranque** (probado con 16 imágenes de 9 distribuciones, con DHCP y con dirección fija)
  - **La dirección fija elegida al crear una VM no se aplicaba** en las imágenes que no llaman `eth0` a su tarjeta. Ahora se busca por su MAC.
  - **Las VM de Debian 12 no leían su configuración**: sin usuario, contraseña ni nombre. Su kernel no tiene controlador para el lector SATA donde iba. Ahora va en uno `virtio-scsi`, que también se puede añadir con la VM encendida.
  - Debian 12 y Arch esperaban dos minutos a la red en cada arranque. En Fedora, dos gestores de red se pisaban y la instalación de paquetes del primer arranque fallaba.
  - **Un clon encendido a la vez que su origen recibía la misma dirección IP.** Las redes de WebKVM distinguen ahora a cada máquina por su MAC, también las que ya existen, y las VM nuevas hacen lo mismo en otras redes si usan netplan (Ubuntu y Debian 12 o posterior).
  - **Volver a aplicar cloud-init para cambiar la contraseña no la cambiaba**, y quitaba la dirección fija. Ahora la cambia en unos segundos, también con la VM encendida, y la red se queda como está si no se pide otra. Una red nueva se aplica al reiniciar la VM.
  - **De varios snippets elegidos solo se aplicaba el último**, y perdía parte de lo que añade WebKVM. Con YAML propio se ignoraban todos, y en los contenedores no se aplicaba ninguno. Ahora se suman, y lo que escribes tú tiene prioridad.
  - El YAML propio admite de verdad `{{ .VM.User }}` y `{{ .VM.Hostname }}`, y un documento que no se puede leer se rechaza antes de crear nada.
  - **Rocky Linux 8 y AlmaLinux 8 no se podían desplegar**: la descarga se rechazaba al terminar, por un tamaño antiguo del catálogo.
  - Snippets incluidos: *Linux Security Hardened* cierra de verdad el acceso por contraseña, los de WireGuard, QEMU Guest Agent y Beszel ya no fallan (el de Beszel deja listo su instalador, porque necesita la clave de tu hub) y el de Docker funciona también en Debian.
  - **En un contenedor sin usuario, la contraseña se perdía**: el panel mostraba un usuario `ubuntu` que no existía. Ahora es la de `root`, y así lo dice.
  - Alpine se quedaba sin DNS con dirección fija, en VM y en contenedores, y su usuario no podía entrar por falta de `bash` y `sudo`.
  - En openSUSE, `sudo` pedía la contraseña de `root`, que nadie conoce.
  - Se puede entrar por SSH con la contraseña en las imágenes que solo admitían clave.
  - Arrancar una VM mientras todavía se estaba creando la dejaba sin configurar. Ahora se rechaza con un aviso.
- **Correcciones: línea de comandos**
  - Estas órdenes nunca funcionaron: `vms clone`, `vms snapshot create`, `vms autostart`, `networks create`, `settings set`, `host disks probe --deep`, y `backup targets`, `jobs`, `schedules` y `run` con el nombre de un destino.
  - `tokens create` no mostraba el token nuevo y `tokens list` imprimía una tabla vacía.
  - Nuevo: `storage download-iso`, y `vms create --image` para partir de una imagen que ya está en un pool.
- **Otras correcciones**
  - La interfaz web deja de esperar una petición que el servidor nunca contesta, y ya no da por fallidas las tareas de más de 10 minutos.
  - **Los canales de notificación se olvidaban en cada reinicio**: los ajustes se guardan ahora en `notify-config.json` (0600). Vuelve a configurar los canales una vez después de actualizar.
  - El jail SSH contaba como ataque la lectura de la clave de host (`ssh-keyscan`, monitorización, otro WebKVM que añade el nodo) y bloqueaba esa máquina una hora. Los accesos fallidos siguen contando.
  - Los destinos SFTP aceptan una línea de `known_hosts` y piden al servidor el tipo de clave fijado: `ssh-ed25519 SHA256:…` fallaba con servidores que también tienen clave ECDSA.
  - Formar un clúster en nodos Debian y Ubuntu nuevos fallaba con `cluster_exists` porque instalar Pacemaker deja un clúster vacío. El instalador y el asistente ahora lo apartan.
  - Con un nodo apagado, la página de Nodos tardaba 6 segundos cada vez, y la lista de instancias, 3 segundos más o menos una vez por minuto. Ya no se espera a un nodo que se sabe caído; se comprueba en segundo plano.
  - Las redes paradas aparecían como activas, y las direcciones DHCP que no caducan mostraban una fecha del año 1.
  - Tres pestañas de Ajustes y varios títulos de tareas estaban sin traducir.
  - Una petición con un cuerpo ignorado y `Connection: close` podía perder la respuesta.
- **Artefactos de release reproducibles**: las fechas salen del commit etiquetado y cada release incluye un `PKGBUILD` de Arch con el checksum de su propio tarball. La copia del repositorio lleva un valor de relleno que `makepkg` rechaza.
- **CI de seguridad**: `govulncheck` se ejecuta en CI y en un workflow semanal de Security, cubriendo Go 1.26.12 y los módulos `golang.org/x/*` actualizados.
- **Base de seguridad**: incluye la actualización de toolchain/dependencias de v0.1.23-fix01 (Go 1.26.12, `golang.org/x/net` 0.64.0, Vite 6.4.6).
- **Verificación y límites**: validado con tests cortos de Go, tests de carrera en CI, unitarios + DOM de frontend, lint, Prettier, simetría i18n, build y `govulncheck`; la validación en laboratorio cubrió copia KVM real y restauración en otro host con imagen base cacheada, además de verificación aislada de restauración. También cubrió un clúster Pacemaker real de tres nodos (SBD, DRBD), copias cifradas por SFTP y S3, copia y restauración con Proxmox Backup Server, programaciones de copias, instantáneas, encendido y actualizaciones ejecutadas por su horario, syslog por UDP, TCP y TLS, nodos con versiones mezcladas, actualización y vuelta atrás con datos, y la interfaz en un navegador. El botón Actualizar solo se puede probar con la versión publicada.

## [0.1.23-fix01] — 2026-12-18

- **Actualización de seguridad**: recompilado con Go 1.26.12 y módulos `golang.org/x/*` actualizados (`x/net` 0.64.0, `x/crypto` 0.60.0, `x/sys` 0.50.0, `x/term` 0.48.0, `x/text` 0.44.0). Corrige los hallazgos HIGH corregibles que bloquearon la puerta de Docker Publish: `CVE-2026-97044`, `CVE-2026-97047`, `CVE-2026-97048`, `CVE-2026-97049` y `CVE-2026-97053` en Go stdlib 1.26.11 y `golang.org/x/net` 0.62.0.
- **Dependencia frontend**: actualización de Vite 6.4.5 → 6.4.6 por `CVE-2026-140097` / `GHSA-p4f5-76q4-ffq7` (RCE crítica en el servidor de desarrollo expuesto a la red).
- **Toolchain**: CI, Release, Docker Publish y el Dockerfile usan ya Go 1.26.12. Sin cambios de API, interfaz, almacenamiento ni HA.

## [0.1.23] — 2026-12-15

**Clústeres con versiones mixtas.** Actualiza todos los nodos en la misma ventana de mantenimiento. Evita operar con versiones distintas. WebKVM 0.1.22 devuelve HTTP 405 en `POST /api/users/sync` y en ese ciclo tampoco se envían los cambios de equipos. Aplica las revocaciones urgentes manualmente en cada nodo antiguo o restringe el acceso hasta completar la actualización. Verifica usuarios y equipos en cada nodo antes de reabrir el acceso.

### Migración y recuperación de copias

- Instala GNU tar, zstd y qemu-img en el host. La migración KVM en vivo requiere CPU compatibles, almacenamiento compartido visible en las mismas rutas y acceso SSH a los nodos implicados. En esta validación se usó un único servidor físico. Falta validar esta candidata entre generaciones de CPU físicas distintas.
- Para congelar los sistemas de archivos, instala e inicia qemu-guest-agent en el invitado y habilita su canal. Si falla la congelación, la copia puede continuar sin ella. La congelación por sí sola no garantiza la consistencia transaccional de las bases de datos. Usa también los procedimientos de copia de la aplicación.
- Si falla el descongelado, Copias muestra un aviso crítico local. Comprueba guest-fsfreeze-status de inmediato. Solo se verificó la alerta local. Quedan sin validar la entrega externa y la verificación automática de contenedores privilegiados.
- Ante un conflicto de migración, el panel puede identificar una definición apagada junto a un invitado activo. Comprueba ambos nodos antes de reintentar. WebKVM conserva ambas definiciones. Las comprobaciones de espacio estiman los requisitos sin reservar capacidad.

### Otros cambios

- **Página de movimiento de clúster**: nueva vista solo para admin en `#/cluster-move` con una barra única de estado, disponibilidad KVM/Incus por nodo, detección del pool `netfs` compartido, movimiento en lote de discos KVM locales al pool compartido (aplanando cadenas de *backing*) y migración por VM con elección de destino.
- **Migración KVM desde el detalle de VM**: nuevo diálogo Migrar VM con detección de almacenamiento compartido, gestión en vivo/frío, aviso de aceleración 3D y bloqueo de migración en frío con la VM encendida; la interfaz navega a la VM en el nodo destino. Las VMs remotas en Multiconsola usan la consola VNC remota con tickets atados al nodo y ventana emergente.
- **Mejoras al mover Incus**: el diálogo detecta pools raíz compartidos, solo activa migración en vivo para VMs con pool compartido soportado y ofrece parar → mover → arrancar para instancias en marcha.
- **Errores accionables**: códigos específicos de migración, clúster Incus y arranque de VM (vídeo 3D/SPICE, CPU, tipo de máquina, firmware/TPM, puentes, discos/ISO, permisos/bloqueo, caché, espacio, RAM, passthrough, SELinux/AppArmor, SSH/transporte, ocupado, transferencia interrumpida) traducidos en `en`/`es`/`ca`, en lugar del texto crudo de libvirt/QEMU.
- **Cuentas de usuario de clúster**: los cambios de usuarios se replican entre nodos libvirt habilitados por el canal SSH del clúster, con revisiones Lamport y desempate por nodo, tombstones persistentes en `users-tombstones.json` aparte (compatible con rollback a binarios anteriores), fusión bidireccional tras una caída, sincronización inmediata y periódica y protección para no dejar el clúster sin ningún admin activo. Las cuentas antiguas divergentes quedan como conflicto y se resuelven explícitamente con `webkvm-cli users promote <usuario...>`; APIs `POST /api/users/sync`, `/sync/now`, `/sync/promote` y CLI `users export|import|sync-state|apply|sync|promote`. Passkeys WebAuthn, subject OIDC, avatar y último login quedan locales en cada nodo.
- **Equipos de clúster**: los equipos y sus miembros se replican entre nodos con las mismas reglas de revisión Lamport, tombstones y fusión offline que los usuarios (`teams-tombstones.json` aparte), manteniendo consistentes en todos los nodos el acceso por grupo y los nombres heredados retirados.
- **Propiedad al migrar VMs**: al migrar una VM se copia su cuenta propietaria al destino sin sobrescribir cuentas locales existentes y el destino vuelve a registrar la propiedad de los discos a partir de los metadatos de la VM. El listado de volúmenes de pools compartidos refresca la caché de libvirt y un repaso periódico de propiedad reconcilia los ficheros creados o borrados por otro nodo tras migrar o eliminar.
- **Seguridad en migración**: la migración en vivo comprueba la compatibilidad de CPU con el nodo destino antes de arrancar QEMU y devuelve `migration_dest_cpu_incompatible` en vez de un error de transferencia engañoso; los desajustes de CPU con `host-model` usan el mismo código. La migración en frío de una VM en marcha se rechaza con `migration_offline_running` (traducido en `en`/`es`/`ca`) para no dejar dos copias del mismo dominio.
- **Resiliencia de sincronización**: el bucle de replicación de usuarios y equipos se recupera de pánicos sin tumbar el servidor, y los ficheros de tombstones de equipos mantienen ocultos los nombres retirados aunque `teams.json` no tenga su registro.
- **Actualizador**: `update.sh` instala ahora el asset `webkvm-cli` correspondiente (con copia anterior y rollback) junto al servidor, y el modo source recompila ambos binarios.
- **Presets de interfaz**: el selector de perfiles de SO vuelve a ofrecer Linux, Windows 11, FreeBSD y Windows heredado.
- **Documentación**: nueva guía de migración de clúster (`docs/CLUSTER-MIGRATION.md` / `.es.md`) con almacenamiento compartido, migración entre nodos, directorio de usuarios y resolución de conflictos.

## [0.1.22] — 2026-12-13

- El inventario permite abrir la consola directamente y plegar los gráficos de la flota. Redes, Multiconsola, Ajustes y Almacenamiento se adaptan a pantallas estrechas.
- Cloud-init asigna identificadores distintos a los snippets creados en el mismo instante. Los identificadores explícitos duplicados siguen rechazándose.
- Las descargas de ISOs permiten pausar, reanudar y cancelar (`POST /api/storage/jobs/{id}/pause|resume|cancel`) con velocidad, tamaño y ETA en la UI, y el cajón de tareas filtra también el historial persistido por pestaña (`En ejecución`, `Completadas`, `Errores`).
- El registro de auditoría encadena cada entrada con SHA-256 (`seq`, `prev`, `hash`) y un sello periódico (`audit.log.seal`), con verificación de integridad en `GET /api/audit/verify` y en la vista de Auditoría.
- El terminal PTY del host asigna terminal de control (`Setctty` vía `pty.StartWithSize`) para que `/bin/login` y la shell no se desconecten al autenticarse.
- Los contenedores Incus soportan parada automática previa al borrado (`DeleteDomain`), restablecimiento de contraseña vía `chpasswd` (`SetUserPassword`, usando `root` por defecto si no hay `ci_user`), telemetría y ejecución de comandos (`GetGuestInfo` / `GuestExec`), y los diálogos de Clonar / Clonado masivo en el detalle de VM.
- El apagado ordenado ofrece confirmación directa de apagado forzado si el SO invitado no confirma a tiempo, y la consola noVNC intenta escritura directa en el portapapeles (`navigator.clipboard.writeText`) con respaldo automático al banner **Copy** si el navegador lo bloquea.
- Consumo de RAM ajustado en `cmd/server` (`SetGCPercent(40)`, `SetMemoryLimit(48 MiB)` si no hay override por entorno y `FreeOSMemory()` tras el arranque).
- Rediseño y unificación visual en `VmOverviewCard`, `BulkActionBar` (sin autostart ni snapshot masivo), `AppStore`, `Settings`/`SettingsTab`, `Media`, `MultiView`, `InitDiskDialog`, `AuditLog`, `ImageHub`, `Users`, el visor `/console/{id}` (`noVNC`/`spice-html5`) y traslado de la copia de configuración del panel (`/opt/webkvm`) a la pestaña «Configuración del panel» en Backups.

## [0.1.21] — 2026-12-11

- Restaurar (y por tanto verificar) un archivo cuyo disco mantiene un fichero base fuera del pool se rechaza con `backing chain leaves the pool`; aplana el disco o mantén su base dentro del pool.
- Las programaciones de copia pueden verificarse solas: `verify: true` (o `PUT {verify:true}`) hace que cada ejecución programada correcta restaure y arranque sus VMs automáticamente, y `POST /api/backup/schedules/{id}/run` ejecuta una programación a demanda con los mismos efectos que un tick del cron. Verificado en vivo: una copia programada a las 17:33 generó su registro de verificación segundos después y el dominio desechable se eliminó.
- Una copia puede verificarse restaurándola: `POST /api/backup/targets/{id}/verify-restore` restaura el archivo correcto más reciente de una VM como dominio desechable en una red aislada, la arranca, espera al agente invitado y la elimina, registrando `passed`, `partial` (el dominio siguió en marcha pero el agente nunca respondió) o `failed` con el motivo. Los resultados se listan en `GET /api/backup/verify-results`. La programación y la insignia en el panel aún no están conectadas. Un resultado `passed` exige que el invitado tenga `qemu-guest-agent` en marcha; sin él la verificación queda en `partial` y nunca se presenta como correcta.
- La formación del clúster en Debian 13 y Ubuntu 26.04 ya no necesita pasos manuales: la sonda de estado ignora el `corosync.conf` de fábrica y el CIB vacío que deja el paquete, el placeholder se aparta (con copia `.webkvm-backup`) al autenticar los hosts, y un nodo cuyo pcsd aún no ha escrito `known-hosts` (pcs 0.12) crea su propia entrada en vez de fallar con `pcsd_local_unavailable`.
- Las direcciones de los nodos del clúster quedan exentas del jail SSH y se desbanean al formarse el clúster, así que unos intentos SSH fallidos entre nodos ya no pueden cortar corosync y tumbar el quórum.
- El plan del clúster puede corregir desde la API el mapeo de hostname que cloud-init deja en `127.0.1.1` (`POST /api/modules/ha/cluster/hosts-fix`, reversible), que antes bloqueaba la formación con `self_resolution` sin forma de arreglarlo.

## [0.1.20] — 2026-12-11

- Las copias a un destino NFS o SMB comprueban ahora que la ruta configurada sea realmente ese montaje antes de escribir nada: si la unidad no está montada, el trabajo falla indicando qué montar en vez de llenar el disco del sistema y reportar éxito.
- Las subidas de copia guardan un inventario por ejecución: una subida SFTP o S3 fallida borra sus objetos parciales y deja el trabajo en error, y una restauración se niega a ejecutarse si falta algún fichero de esa ejecución, en vez de restaurar menos VMs y reportar éxito.
- Las copias incrementales se niegan a arrancar si la selección contiene contenedores, que el modo incremental no puede capturar, en vez de generar un archivo con solo la configuración y estado correcto.
- Una copia que omite un disco (ausente en el dominio o por encima del límite de tamaño) registra ahora la VM, el disco y el motivo en el trabajo, y la restauración rechaza ese archivo incompleto.
- La aceleración 3D (egl-headless/virgl) falla ahora con un mensaje accionable cuando el host no puede cargar `libEGL.so.1`, en vez de aceptar la VM y dejar una que muere con "Couldn't open libEGL.so.1"; el instalador standalone, el `.deb` y el `.rpm` incluyen las librerías gráficas (`libegl1` / `libglvnd-egl`) para que funcione sin pasos extra.
- La tarjeta de actualización de Estado del sistema reintenta un par de veces la comprobación de versión, así que una primera consulta lenta a la API de GitHub ya no deja "No se pudo comprobar" en pantalla hasta pulsar Actualizar.

## [0.1.17-fix01] — 2026-12-07

- Evita que la ausencia de `/etc/webkvm` o de los directorios de libvirt bloquee el arranque y recrea el directorio de configuración antes de actualizar instalaciones standalone.

## [0.1.19] — 2026-12-11

- "Backup now" de una VM KVM resuelve ahora el ID canónico antes de ejecutar, así que respalda la máquina de verdad en vez de terminar con éxito con solo el archivo de config; el historial de backups por VM casa por el mismo ID.
- Borrar una VM con sus discos elimina ahora toda la cadena de backing qcow2, incluido el disco base que dejaba atrás un snapshot externo, sin tocar bases compartidas o ajenas.
- Borrar un snapshot que aún tiene snapshots más nuevos falla ahora con 409 en vez de borrar toda la cadena, y la retención programada deja de arrastrarlos; borrar una VM elimina también los volúmenes overlay de sus snapshots.
- Un restore fallido ya no deja discos extraídos sueltos, una ejecución de backup fallida no puede desalojar puntos de restauración buenos en la retención, y un job con panic se marca como fallido en vez de quedarse en `running` para siempre; una ejecución programada ya no puede tumbar el servidor.
- Proxmox Backup Server pasa a ser un destino de backup (`pbs`): repositorio, namespace, fingerprint y cifrado opcional, mediante `proxmox-backup-client` para subir, listar, restaurar y borrar snapshots sueltos (`snapshot forget`), nunca un prune de grupo. La verificación la hace el servidor PBS y el modo incremental se rechaza.
- Restaurar desde PBS asocia ahora el nombre de snapshot que expone el listado (`webkvm-pbs-<run>.pxar`) con su ejecución; elegirlo fallaba con "PBS restore file not found" después de descargar el snapshot entero.
- Restaurar un archivo de contenedor ya no falla la comprobación de seguridad por los enlaces simbólicos que tiene un sistema de ficheros real (`/etc/alternatives`, `/etc/ssl/certs`): se aceptan los absolutos y los relativos que se quedan dentro, y se siguen rechazando los miembros escritos a través de un enlace absoluto, los hardlinks con destino absoluto y las rutas que escapan del directorio de extracción.
- Importar un backup de contenedor exportado con el formato `.tar.zst` por defecto vuelve a funcionar: la capa zstd se expande antes de la restauración de Incus, que solo acepta gzip.
- Importar un backup de contenedor cuyo nombre ya existe responde 409 con un mensaje claro en vez de un 500 de la restauración, y un `name` explícito se comprueba antes de tocar el backend.
- Los tokens de API exigen ahora el rol de operador: un viewer ya no puede acuñar una credencial de larga duración desde la sesión web.
- Un login web fallido ya no bloquea la IP de origen en todo el host: el jail web solo cierra el puerto del panel, así que cinco contraseñas malas detrás de un NAT compartido ya no dejan sin SSH ni sin el resto del plano de gestión durante 15 minutos. Los bans de SSH mantienen el bloqueo total.
- Exportar un contenedor a Proxmox escribe `limits.memory` como el número en MB que espera `pct.conf` (`512MiB` ya no se convierte en `512MIB`, que Proxmox y el importador rechazan), así que un export de WebKVM se puede volver a importar.
- Cierra el repaso de seguridad pendiente: el login exige cuerpo JSON y origen de confianza, el MFA pendiente queda atado a la época de sesión y los códigos de un solo uso solo se consumen tras una escritura durable, se persisten los contadores de firma de passkeys, la revocación de sesión se sincroniza a disco y logout/refresh fallan en vez de aceptar una revocación no durable, y el refresh tiene límite. Los tickets de consola quedan atados al nodo y la VM resueltos (también el portapapeles), la ejecución de invitado y el historial de métricas autorizan el workload canónico, y la actualización de VM resuelve el backend una sola vez.
- Endurece almacenamiento y cuotas de punta a punta: mover discos e ISOs, subir, adjuntar y reemplazar prueba propiedad e identidad exacta del volumen; un ISO compartido solo se adjunta como CD-ROM de solo lectura; los discos subidos son solo del dueño; los volúmenes sueltos cuentan en la cuota; la importación reserva cuota antes de publicar propiedad y solo borra los ficheros que creó; las copias verifican host keys por SFTP, conservan los bytes crudos y escriben archivos acotados, y la retención ignora ámbitos desconocidos.
- Acota el manejo de peticiones: los cuerpos que no son subidas se limitan a 1 MiB con 60 s de lectura, mientras las subidas amplían el plazo por lectura; las plantillas de cloud-init usan sustitución de un solo paso con tope de 1 MiB y 32 snippets; el listado de auditoría tolera registros de más de 1 MiB; y los discos de appliances se preparan y publican de forma atómica con la propiedad registrada antes de adjuntar. La CLI verifica TLS por defecto, rechaza degradaciones HTTPS→HTTP y guarda las sesiones por origen del servidor.
- Desviación deliberada del conjunto de parches original: la cuota de un clon KVM se cobra a quien lo pide, no al dueño de la VM origen, para que un usuario sin cuota no pueda clonar una VM compartida y gastar la de otro. Se elimina el test obsoleto del barrido por nombre, sustituido por la limpieza por volumen exacto.

- Añade la migración desde Proxmox VE en su propio apartado **Migración**, solo para administradores: una VM QEMU o un contenedor LXC se extraen por SSH y el resultado entra por la misma ruta de importación endurecida que una restauración. El asistente del nodo tiene cuatro pasos y tres formas de conectar (contraseña de root, un token propio o preparar el nodo a mano con los comandos `pveum` y la clave del clúster), y al terminar muestra qué ha creado: rol, usuario, token, clave autorizada y huellas fijadas. *Desconectar* lo retira todo, incluida la clave de `authorized_keys` del nodo. Cada nodo conectado permanece en la lista, con su propia comprobación y desconexión.
- Comprueba antes de migrar: cada invitado pasa una comprobación previa de espacio, herramientas del nodo, pool, nombre y red, e Importar sigue deshabilitado mientras una línea falle. Se pueden marcar varios invitados y se importan de uno en uno; un fallo no detiene a los demás y se puede reintentar. Un informe separa lo creado, lo que no se migró (snapshots, variables EFI, TPM) y los fallos.
- Explora las carpetas del nodo Proxmox desde el asistente de migración y la tarjeta de exportación: el selector recorre subcarpetas por la conexión SSH ya fijada, muestra el espacio libre y es de solo lectura. Las rutas se validan en el servidor (absolutas, sin `..`, sin caracteres de control, con `/proc`, `/sys` y `/dev` denegados), el listado se corta a 500 entradas y cada llamada expira a los 5 segundos.
- Exporta un contenedor Incus a un nodo Proxmox en sentido inverso: la tarjeta elige nodo guardado, contenedor, carpeta destino y un VMID opcional; el servidor pide al nodo un VMID libre, convierte la exportación a un archivo `vzdump`, comprueba el espacio, la sube por SFTP, verifica el tamaño remoto y borra todo temporal si falla. El contenedor de origen no se para ni se arranca, y las VMs KVM siguen deshabilitadas porque Proxmox necesita VMA, que no está implementado.
- Los snapshots aparecen con su nombre en el inventario y el preflight, y el informe de importación dice claramente que no viajan: ni `vzdump` ni una copia de Incus los incluyen.
- La casilla de importación pasa a llamarse «Arrancar al reiniciar el nodo», porque solo pone `boot.autostart` y no arranca la copia.
- Deja elegir la carpeta temporal del nodo en vez de asumir `/var/tmp`, para nodos con la raíz pequeña; la comprobación mira el espacio libre de esa ruta.
- Busca nodos Proxmox en la red local del servidor desde la página o con `webkvm-cli pve discover`; `webkvm-cli pve preflight` hace las mismas comprobaciones y termina con código 1 si alguna falla.
- Los pools de contenedores (Incus) de tipo directorio ahora miden su propia carpeta, así su tarjeta muestra el contenido y la disponibilidad como los de KVM e ISO en vez de "uso no reportado". El recorrido tiene presupuesto y caché, y un pool que no termina de recorrerse sigue apareciendo como desconocido en lugar de con una cifra parcial.
- Muestra el explorador de carpetas locales al crear un pool de almacenamiento para contenedores (Incus) como directorio, igual que en los pools de KVM, ISO y backup.
- Sube los bordes de los campos a 3:1 en los tres temas, hace accesible por teclado el cajón móvil (`aria-expanded`, Escape, foco retenido dentro), mantiene el orden de los encabezados y deja que las descripciones de página y los pasos del asistente envuelvan en vez de cortarse.
- Sube a 11 px el texto funcional de 10 px, pone las etiquetas de grupo de la barra lateral en minúscula, anima propiedades concretas en vez de `transition-all`, oculta los iconos decorativos a los lectores de pantalla, aplana tarjetas anidadas y borra los degradados sin uso.
- Exige apagar un contenedor Incus en marcha antes de eliminarlo y explica cuándo un cambio de vCPU KVM requiere apagar y arrancar la VM.
- Corrige los contadores de alertas y opciones de CPU, y da a la barra de MultiView títulos traducidos, nombres accesibles y estados pulsados en sus controles de icono y alternancia.
- Elimina el historial y los agregados de métricas locales al borrar una instancia.

- Cierra cuatro formas de saltarse un rol: el `mode` de la migración es ahora una opción fija y no un fragmento de shell, la pertenencia a un equipo de un volumen sale del almacén de equipos (un equipo borrado ya no da acceso), `UpdateDisk` demuestra la propiedad del disco igual que `CreateDisk`, y guardar nodos Proxmox a la vez conserva todos (escritura con cerrojo y fichero temporal único).
- Aplica las cuotas de disco a copias y movimientos entre pools, cobra el clon al usuario que lo pide y traslada los registros de propiedad junto con los discos al cambiar una VM de pool.
- Corrige el pánico con una huella de nodo malformada, entrecomilla el puerto SSH no estándar en `known_hosts`, admite nodos IPv6, guarda la ruta de la clave SSH de un nodo adoptado y evita que un preflight diga OK cuando una comprobación no pudo ejecutarse.
- Importa con el nombre que indica el archivo cuando no se da uno, valida nombre y propósito del pool antes de lanzar `vzdump`, y da ruta por defecto solo a los pools de contenedores respaldados por un directorio.
- Muestra «uso no reportado» cuando falta la carpeta de un pool de contenedores, en vez de un 0 B seguro de sí mismo.
- Mantiene el acento brillante en los temas oscuros para que el texto siga legible, mientras los botones rellenos usan un tono oscurecido que cumple AA; cada chip, pestaña y botón relleno que aún pintaba texto blanco sobre el acento brillante pasa a ese tono. Un test de tokens falla si un tema baja de 4,5:1 o si un componente vuelve a poner texto blanco sobre el acento. Además restaura un único foco de 3:1, hace visible el interruptor apagado, devuelve el hover al botón principal y convierte la tira de pestañas de almacenamiento en pestañas reales.
- Mantiene visible la acción principal del asistente de migración a 390 px, deja de repetir los botones de primer uso con la lista de VMs vacía, encaja los pools en una fila mostrando el espacio libre y alinea System status con sus tarjetas.
- Detiene el sondeo de descarga de ISO cuando falla, muestra el error al listar volúmenes en vez de un pool vacío, bloquea el segundo envío de contraseña y muestra fechas en vez del prefijo del fichero en las últimas copias.
- Deja elegir la red de la copia en los diálogos de importación: mantener la IP del contenedor, pasar la primera NIC a DHCP o poner una IP estática nueva (escrita dentro de `/etc/network/interfaces`). Se añade un aviso cuando esa IP ya responde en la LAN (ARP, ICMP o TCP), y la copia recibe una MAC nueva salvo que marques *conservar MAC*. También corrige la actualización de Incus que fallaba en silencio con «Volatile idmap keys can't be deleted», que impedía aplicar la red elegida y el autostart.
- Conserva la red de un contenedor LXC migrado: el importador de vzdump lee `net0…netN` y crea la NIC correspondiente (nombre de interfaz, MAC, bridge con `vmbr0 → br0`), además de `unprivileged`, `nesting` y `onboot`. La dirección se queda en el `/etc/network/interfaces` del propio contenedor, porque Incus rechaza una IP estática sobre un bridge no gestionado. La exportación de vuelta a Proxmox vuelve a escribir `net0`, así que el viaje de ida y vuelta ya no pierde la NIC.
- Endurece las cuentas locales: las contraseñas necesitan 12 caracteres (16+ no exige mezcla), bcrypt pasa a coste 12 con rehash transparente en el siguiente inicio de sesión, los códigos de respaldo se guardan solo como hash bcrypt y se migran al cargar un fichero antiguo, y las cuentas inexistentes o desactivadas ya no responden más rápido que las reales.
- Muestra un comando de huella que el nodo acepta: `ssh-keygen` admite un solo `-f` por ejecución, así que el paso manual recorre todas las claves del host en vez de fallar con «Too many arguments».
- Hace que las ventanas estrechas aguanten: las etiquetas largas de bond envuelven en vez de salirse, las acciones por interfaz y las tarjetas de nodo reciben espacio antes de partirse en dos, y la tira de pestañas de almacenamiento cabe a 1440 px y solo hace scroll por debajo.

## [0.1.18-fix01] — 2026-12-07

- Un pool `dir` de Incus ya no muestra el espacio usado del sistema de ficheros del host como si fuera suyo. La tarjeta del pool y la pestaña LXC dicen "uso no reportado" y las métricas omiten el pool, con la capacidad intacta; el uso real exige recorrer el sistema de ficheros y aquí no se inventa.
- Un pool de libvirt en marcha que apunta a un directorio de otra instancia ya no se redefine en el directorio de datos de este servidor. El conflicto queda en el log y el pool sigue sirviendo a su dueño; un pool parado o huérfano se sigue recreando.
- Crear un pool de almacenamiento que falla ahora registra nombre, tipo, propósito, ruta y causa, así que un 500 deja rastro en el servidor.

## [0.1.18] — 2026-12-07

- Borrar un equipo retira su nombre: el acceso que daba la lista de grupos heredada sigue revocado y un reinicio no recrea el equipo. Volver a crear un equipo con ese nombre levanta la retirada.
- Borrar una VM con sus discos conserva el registro de propiedad de todo disco que el barrido deba mantener (bloqueado, en uso o base de un clon enlazado), así que sigue con su dueño y sigue contando en la cuota.
- Redimensionar un volumen registra su tamaño nuevo, así que un volumen suelto ampliado se cobra en la cuota con su capacidad real.
- El alta de VM mantiene la reserva de disco en los dos caminos, disco nuevo y disco existente, así que dos altas simultáneas no pueden superar la cuota; la reserva dura 30 minutos en vez de 5.
- La prueba de rutas mutantes falla si un grupo de rutas se asigna a una variable que no puede seguir, y el desacople de un dispositivo espera con un plazo en vez de dormir un tiempo fijo.
- En pantallas táctiles cada botón, enlace, campo y conmutador cumple el objetivo de 44 px, ningún badge baja de 10 px y una etiqueta recortada muestra su texto completo al pasar por encima. La barra de pestañas de Almacenamiento conserva su ancho y difumina el borde que aún tiene pestañas.
- El alta de VM comprueba los discos existentes frente a las cuotas global y por pool, y la inspección de discos usa la ruta canónica validada.
- Los volúmenes de almacenamiento llevan dueño. Redimensionar, mover, montar un disco existente y el barrido de discos al borrar una VM exigen que el volumen pertenezca al solicitante o a uno de sus grupos; el barrido conserva y avisa de los volúmenes de otro usuario. Los volúmenes sin dueño registrado (creados fuera de WebKVM o no atribuibles en la migración) siguen en manos del administrador.
- El rol que decide la autorización se relee del registro del usuario en cada petición: degradar a un administrador, desactivar una cuenta o borrarla surte efecto en la siguiente petición en vez de esperar a que caduque el token de sesión. Los tickets de consola resuelven el rol igual.
- La visibilidad de pools falla cerrado si falta el almacén de usuarios o el registro del usuario, y el servidor no arranca sin almacén de usuarios.
- Una prueba de regresión falla si se registra una ruta mutante de la API sin guardia de rol o capacidad.
- Los discos sueltos subidos cuentan desde entonces en la cuota de disco, así que ya no se pueden acumular subidas fuera de la cuota; encender una VM existente no queda bloqueado por ellos.
- La cuota de disco queda reservada mientras dura el alta de una VM, así que dos altas simultáneas ya no pueden pasar la misma comprobación y sobrepasar la cuota.
- El informe de cuota muestra un cubo de solo lectura `unassigned`: instancias y discos que no pertenecen a ninguna cuenta (VMs sin dueño registrado), para que el administrador vea la capacidad que queda fuera de toda cuota.
- Los grupos son ahora equipos de primera clase con miembros gestionados por el administrador (`/api/teams`). Las listas de grupos libres se migran en el primer arranque. Un nombre que existe como equipo se gobierna por el equipo, así que quitar a un miembro revoca el acceso aunque su lista heredada siga nombrándolo, y un reinicio no restaura la membresía. Los equipos solo gobiernan el acceso a VMs, no las cuotas.
- Para eliminar una VM ahora se exige ser su propietario o administrador, aunque otro operador tenga acceso por grupo o etiqueta.
- Los usuarios con cuota de disco global o del pool ya no pueden crear volúmenes sueltos en ese pool hasta que se pueda contabilizar su propiedad y consumo; un administrador puede gestionarlos.
- El acceso con passkey usa credenciales discoverable sin revelar si existe un usuario. Los orígenes WebAuthn proceden del host o la configuración del servidor; `WEBAUTHN_RP_ORIGIN` es obligatorio con `WEBAUTHN_RP_ID`. Las ceremonias pendientes tienen un límite.
- El panel de tareas distingue un historial no disponible de un resultado vacío, permite reintentar y conserva el historial anterior si falla la actualización.
- Las consultas del histórico de métricas reservan cada serie una sola vez según sus muestras reales, reduciendo memoria temporal sin cambiar la retención ni rellenar las muestras ausentes con ceros.
- La retención protege las ejecuciones compartidas por cadenas incrementales que se conservan, se detiene si no puede verificar sus dependencias y mantiene el catálogo si un borrado queda a medias.
- El actualizador standalone recupera el binario anterior si falla el arranque o la comprobación de salud. Las releases incluyen un script actualizador verificable y el flujo de publicación impide subir archivos bajo una etiqueta de otro commit.
- Estado del sistema muestra la release estable o el commit que ofrece, distingue un error de consulta y ofrece la versión estable a instalaciones que ejecutan una candidata del mismo número.
- Los clones KVM y las altas desde una imagen en caché crean discos sin sustituir archivos existentes. Ejecuta el clonado en el servidor WebKVM que gestiona los discos de origen.
- Las etiquetas y ayudas de Ajustes siguen el idioma seleccionado en inglés, español y catalán.
- Los usuarios nuevos de Cloud-Init necesitan contraseña para usar sudo salvo que se active sudo sin contraseña. El preset Ansible activa esa opción y muestra un aviso. El nesting de Incus requiere una solicitud explícita y permisos.
- El passthrough PCI de KVM requiere IOMMU habilitado. La pestaña de hardware indica cuándo faltan el inventario PCI o los datos de diagnóstico de IOMMU.
- WebKVM audita las altas, bajas y actualizaciones externas de instancias de todos los proyectos del daemon Incus local conectado. La entrada guarda el nombre, el proyecto y el tipo cuando está disponible.
- El alta confirmada devuelve el ID y un aviso si falla una consulta o configuración posterior. Si falla la definición KVM, solo se revierte el nuevo disco raíz cuando libvirt confirma que el UUID de la petición no existe.
- El asistente evita envíos duplicados, bloquea la reutilización de discos de VM en uso e indica la disponibilidad de SPICE. Las contraseñas de cloud-init admiten entre 6 y 64 caracteres.
- Los formularios de contenedores identifican el modo privilegiado y guardan cambios de CPU sin enviar ajustes de hardware de KVM. Las respuestas de contenedores omiten los campos de Arranque Seguro, TPM, watchdog y puerto serie.

## [0.1.16-fix01] — 2026-12-04

- Estado del sistema busca commits nuevos en la rama remota de GitHub configurada, aunque la versión siga siendo la misma.

## [0.1.16] — 2026-12-02

Versión de corrección: el alta de nodos por web vuelve a funcionar en las
versiones de pcs que traen Ubuntu 24.04 y Debian 13, sin reabrir la exposición
del token de pcsd que cerró la 0.1.15. Una auditoría de solo lectura de la
interfaz destapó además varios fallos de creación y de telemetría, corregidos
aquí.

### Añadido

- **Visibilidad del pin de pcsd**: `GET /api/modules/ha/cluster/status` devuelve ahora `pcsd_pins` (host → fijado) y `ClusterStateBadge` muestra `N/M certificados de pcsd fijados`, nombrando los nodos que no lo están. El pin es de confianza en el primer uso, así que el operador tiene que poder ver si a un nodo le falta el pin o está obsoleto sin abrir el JSON a mano.
- **Gate de evidencia de release**: `scripts/check-ha-evidence.sh`, `make release-check` y un paso `HA evidence gate` en `release.yml` fallan cuando §10 de **ambos** runbooks HA no tiene una entrada que cite la versión que se libera. La regla solo existía en prosa y se violó una vez: la 0.1.15 salió con un alta que no podía funcionar en `pcs 0.12`.
- **Detalle de auditoría de VM**: `vm.create` registra ahora el tipo de instancia y el hipervisor, y `vm.update` guarda el nombre, el tipo y cada campo modificado con su valor anterior y nuevo (`vcpus`, `ram_mb`, `disk_gb`, SO, chipset, arranque seguro, TPM). La fila del update era `detail: nil`, así que la auditoría no podía responder "qué cambió en qué VM".
- **La política de firewall efectiva es visible**: `GET /api/firewall/host` devuelve `management_cidrs` y la página de firewall del host muestra que los puertos 22 y 8080 siempre están restringidos a esas subredes, en lugar de decir "sin reglas input" mientras la regla de descarte estaba activa.

### Corregido

- **Un reintento con el alta en vuelo devuelve el mismo job**: el gate de estado se ejecutaba antes de mirar la idempotencia, así que repetir `POST /api/modules/ha/cluster/nodes` con la misma `idempotency_key` respondía `409 action_not_allowed join_job_running` en lugar de reenganchar el `job_id`. La clave existe justo para eso. `TestAddHAClusterNodeReplaysInFlightJobInsteadOfRefusing` lo fija.
- **El rechazo por coherencia DNS se explica solo**: el error muestra ahora a qué resuelve el nombre y la línea exacta para `/etc/hosts`, en lugar de solo "no coincide".
- **El alta por web era imposible con `pcs 0.12`**: `pcs` dejó de escribir `ssl_cert` en `/var/lib/pcsd/known-hosts`, así que la fijación fail-closed de la 0.1.15 no tenía contra qué comparar y todo preflight de alta se rechazaba. WebKVM ahora registra la huella del certificado de pcsd cuando el operador autentica un nodo (`pcs host auth`), la guarda en `DATA_DIR/pcsd-pins.json` (modo `0600`, escritura atómica) y verifica contra ella todas las sondas posteriores; se sigue aceptando `known-hosts.ssl_cert` en versiones antiguas de pcs. Un nodo ya confiado en `known-hosts` pero autenticado antes de esta versión aprende su pin en el primer contacto (mismo modelo que `known_hosts` de SSH), así que actualizar no obliga a reautenticar. Si el certificado no se puede leer, la autenticación y la sonda fallan con `pcsd_pin_missing`, para que el problema aparezca en el paso donde se puede arreglar.
- **Una verificación fallida ya no marca como fallido un borrado completado**: `verifyTargetCannotRejoin` se ejecuta después de `pcs cluster node remove`, que no se puede deshacer. La falta de pin o de host de confianza se informa ahora como limitación en el log del job en lugar de fallar con el nodo ya expulsado.
- **Avisos de dependencias de desarrollo**: `minimatch` 11.0.3 → 11.0.10 (`GHSA-cf2h-pxjq-68xw`), `cross-spawn` 7.0.6 → 7.1.2 (`GHSA-ghv9-86vm-4v8m`) y `ws` 8.21.3 → 8.23.1 (`GHSA-37g9-w4hg-h9qr`). Las tres son solo de compilación y pruebas; `npm audit` queda limpio y ninguna llega al bundle publicado.
- **El asistente de contenedor ya no crea una VM KVM**: con Incus desactivado, la petición caía en libvirt, que ignora el tipo y creaba un dominio KVM etiquetado como VM aunque el operador hubiera pedido un contenedor. La API ahora falla cerrada con `409 container_backend_disabled` y el paso Revisar deshabilita Crear con el motivo.
- **La ficha de la VM ya no etiqueta mal la red**: una interfaz conectada a un bridge solo tiene `<source bridge='...'>`, así que `Network` quedaba vacío y la ficha caía en la red `default` de libvirt. Ahora se lee el bridge aplicado (`br0`) del XML del dominio. La VM siempre estuvo en `br0`; la ficha era la que mentía.
- **El uptime del nodo es el del host, no el del backend**: la ficha mostraba `time.Since(startedAt)`, así que reiniciar webkvm parecía un reinicio del host y produjo un falso hallazgo de "reinicio no registrado". `/api/health` informa ahora `host_uptime_sec` desde `/proc/uptime` (los nodos antiguos caen al uptime del proceso) y la sonda local también lo lee.
- **Una sola definición de RAM**: el panel contaba la caché de página como usada (`MemFree` se leía antes que `MemAvailable` en `/proc/meminfo`), así que un host ocioso con 1,2 GB en uso marcaba 71,7 % mientras la ficha del nodo marcaba 8 %. Ambos usan ahora `MemAvailable`.
- **El uso por pool es el contenido del pool**: libvirt informa la asignación del sistema de ficheros para un pool dir, así que todos los pools dir del mismo sistema mostraban el mismo número (un pool de ISOs vacío leía ~15 GB). Los pools dir suman ahora sus volúmenes.
- **El gateway de la red es la ruta por defecto real**: `gatewayFromCIDR` asumía que la IP del bridge es el gateway, lo que solo vale para bridges NAT; en `br0` devolvía la propia dirección del host. Ahora gana la ruta por defecto (`/proc/net/route`), manteniendo el comportamiento anterior para bridges NAT.
- **Usuarios y Auditoría usan la misma zona horaria**: la página de Usuarios pintaba la marca UTC en crudo y la de Auditoría la convertía a hora local, así que el mismo login aparecía con una hora de diferencia. Ambas usan hora local.
- **"Respaldado:" ya no afirma una cobertura que no existe**: la etiqueta del destino describía el filtro de VMs, no una copia hecha, así que un destino con cero programaciones decía "Respaldado: todas las VMs". Ahora dice "Incluye:".
- **La auditoría declara su cobertura**: el subtítulo prometía "trazabilidad inmutable"; ahora dice que registra inicios de sesión, eventos de seguridad y las operaciones de WebKVM, y que los cambios hechos directamente con Incus o libvirt pueden faltar. Una búsqueda vacía no prueba que no pasó nada.
- **El alta de contenedores falla cerrada contra el backend real, no contra el ajuste**: con el flag de Incus activo pero el socket del daemon inexistente (Incus sin instalar), el backend efectivo seguía siendo solo KVM y una petición de contenedor creaba una VM KVM. El handler pregunta ahora al backend si tiene secundario Incus (`container_backend_unavailable`) en lugar de fiarse de `server.incus_enabled`. Crear un _pool_ de contenedores falla cerrada igual: sin Incus se creaba un pool dir de libvirt etiquetado "container", que el asistente ofrecía como real.
- **La ruta del pool de contenedores es opcional de verdad**: una ruta vacía llegaba al validador del XML de libvirt y fallaba con `invalid target path "" (must be absolute)`. Los pools de contenedores usan ahora `DATA_DIR/pools/<name>` por defecto, como prometía el formulario.
- **Aviso de VLAN en bridges del host**: la ficha decía "network not found" para `br0` porque lo buscaba como red de libvirt. Los bridges del host informan ahora de su estado real de `vlan_filtering`.
- **El terminal del host deja de reconectar cada 60 s**: `/bin/login` cierra el aviso de login tras 60 s de inactividad, el socket se cerraba y el cliente reconectaba sin fin, escribiendo un par connect/disconnect en la auditoría cada minuto (852 eventos desde una sola pestaña). Tras dos sesiones cortas el cliente se detiene y explica por qué; las consolas de VM siguen reintentando.
- **La pista del agente invitado es neutra**: fijaba `apt`; ahora apunta al gestor de paquetes de la distribución (apt, dnf, pacman o apk).
- **El passthrough IOMMU avisa del grupo completo**: adjuntar un grupo pasa todos sus dispositivos a la VM, y la tarjeta lo dice ahora antes de pulsar.
- **Accesibilidad/i18n**: la barra lateral ya no tiene dos entradas llamadas "Sistema", y cada botón "Ver JSON" de la auditoría tiene nombre accesible con la acción y la marca de tiempo.

### Documentación

- **Runbook HA §10.5** recoge la revalidación de `v0.1.15-fix01` que destapó el defecto del alta, con la evidencia de `known-hosts` en `pcs 0.12.1`.
- **`RELEASING.es.md` §8**: la entrada del runbook debe citar el tag publicado, y las alertas de CodeQL en rutas HA se revisan y descartan con justificación escrita antes de etiquetar.

### Limitaciones conocidas

- **Las descripciones de los ajustes están solo en inglés**: el texto bajo cada ajuste viene del esquema del backend (`configstore/defaults.go`), que no tiene traducciones, así que la interfaz en español muestra ayuda en inglés. Localizar el esquema es una función aparte, no un arreglo de un fichero.

## [0.1.15] — 2026-11-29

Release de automatización del ciclo de vida de clúster y seguridad HA: rechazo fail-closed en hosts Proxmox VE, confirmación honesta al desactivar el módulo, jobs asíncronos de autenticación/unión/retirada ordenada de nodos y máquina de estados del clúster derivada del servidor.

### Añadido

- **Rechazo en hosts gestionados por Proxmox**: `ha.PVEManaged` comprueba montajes en `/etc/pve`, `/etc/pve/corosync.conf`, la unidad `pve-cluster` y `pveversion` + `corosync.conf`, fallando cerrado ante errores de sonda. Los endpoints de mutación de clúster, módulo HA, cargas, mantenimiento y VMs liberadas rechazan la ejecución con HTTP `409` (`PROXMOX_MANAGED`); `ClusterEnv.Plan`, `SetupManager`, `HostAuth`, `JoinClusterNode` y `RemoveClusterNode` aplican la misma guarda, y la UI bloquea mutaciones HA apuntando al modelo en VMs Ubuntu + `fence_pve`.
- **Confirmación honesta al desactivar `modules.cluster_ha`**: `PUT /api/modules/ha/disable` (junto con `POST`) y `PUT /api/settings` rechazan desactivar `modules.cluster_ha` con HTTP `409` (`PACEMAKER_RUNNING`) salvo que se envíe `acknowledgePacemakerRunning: true` cuando `corosync`/`pacemaker` estén activos o su estado no pueda leerse (fail-closed); un job HA en curso bloquea la desactivación con `409 cluster_operation_busy` aunque se haya marcado el ack. Desactivar nunca detiene los servicios del clúster; `ClusterModuleCard` exige marcar la casilla de confirmación en el diálogo y vuelve a sondear el estado vivo al reactivar.
- **Autenticación de hosts y unión asíncrona de nodo por web**: `POST /api/modules/ha/cluster/auth` ejecuta `pcs host auth -u <user> <hosts...>` manteniendo credenciales solo en memoria y entregándolas mediante un PTY aislado con eco desactivado y limpieza de secretos (`sysutil.OSCommandRunner.RunPTY`), nunca en argv, disco ni logs. `POST /api/modules/ha/cluster/nodes` lanza un job asíncrono (`GET /api/jobs/{id}`) con deduplicación por `idempotency_key`, 8 preflights bloqueantes (no pertenecer ya al clúster, coherencia DNS directa/inversa, sincronización horaria, compatibilidad de versiones `pcs`/`corosync`/`pacemaker`, nodo sin clúster previo, salud del clúster, alcanzabilidad de puertos 2224/5405 y backup de CIB + `corosync.conf`), `pcs cluster node add --start --enable`, verificación en línea, limpieza del nodo entrante si falla a mitad y UI `ClusterNodeJoin`.
- **Máquina de estados del clúster derivada del servidor**: `ha.DeriveClusterState` / `ProbeClusterState` calcula `absent`, `forming`, `formed`, `degraded`, `removing` o `unknown` (fail-closed) en cada `GET /api/modules/ha/cluster/status` a partir de sondas vivas de `crm_mon`, CIB, `corosync.conf`, systemd y DRBD más marcadores de transición activa/interrumpida (`ha-transition.json`), devolviendo `reasons[]` y `allowed_actions[]`. Los handlers de mutación aplican `allowed_actions` en servidor (`409 action_not_allowed`), y `ClusterStateBadge`, `ClusterWizard`, `ClusterModuleCard`, `HaNodeOps` y `Nodes` restringen acciones y muestran los motivos.
- **Retirada ordenada de nodo por web**: `DELETE /api/modules/ha/cluster/nodes/{name}` lanza un job asíncrono (`GET /api/jobs/{id}`) que exige confirmación exacta tecleando el nombre del nodo (`400 confirmation_required`), admite deduplicación por `idempotency_key`, ejecuta 5 preflights bloqueantes (objetivo en línea, limpio y no local; sin cargas activas ni fijadas en exclusiva; redundancia DRBD rechazando la última réplica `UpToDate` con `last_drbd_replica` o `<2` réplicas `UpToDate` supervivientes con `storage_redundancy_risk`; quórum superviviente y `auto_tie_breaker`; y backup de CIB + `corosync.conf`), evacúa si procede, ejecuta `pcs cluster node remove` reanudable, verifica que el objetivo no pueda reincorporarse solo, ofrece guía CLI de reincorporación y añade UI `ClusterNodeRemove`.
- **i18n**: añadidas traducciones `en`, `es` y `ca` para las nuevas cadenas de ciclo de vida de clúster, rechazo Proxmox y desactivación del módulo.

### Corregido

- **Interbloqueo entre join y remove**: las comprobaciones de operación única de join y remove tomaban `joinMu` y `removeMu` en orden inverso, así que un `POST /cluster/nodes` y un `DELETE /cluster/nodes/{name}` simultáneos podían colgar la API HA y todas las sondas de estado. Ambos flags son ahora atómicos, y `TestJoinAndRemoveRunningChecksDoNotDeadlock` fija el arreglo.
- **El pinning TLS de pcsd falla cerrado**: la sonda del joiner rechaza la conexión cuando `known-hosts` no trae `ssl_cert`, en vez de enviar el token de pcsd a un par cuyo certificado no puede verificar.
- **Idempotencia de join con scope por host**: reutilizar un `idempotency_key` con otro `host` ya no devuelve el job del primer host.
- **Sin éxito falso en la UI de join/remove**: una respuesta 2xx sin `job_id` muestra un error en lugar de "eliminado/añadido correctamente".
- **Los reintentos repiten el job, no lo duplican**: `ClusterNodeJoin` y `ClusterNodeRemove` conservan el mismo `idempotency_key` entre reintentos, así que una respuesta perdida reengancha el job original en lugar de encolar un segundo join o borrado.
- **Paridad de `ApplyLiveSettings` con el esquema**: `POST /api/settings/apply-live` contempla ahora todos los campos `HotReload: true` de `configstore.DefaultSchema()`, verificado mediante `TestApplyLiveSettings_CoversAllHotReloadSchemaFields`.
- **Sondas XML de Pacemaker y salud DRBD**: `parsePacemakerStatusXML` extrae ahora `last_update`, `current_dc@present`, atributos `unclean`/`pending`/`health` de nodos, `failed`/`blocked`/`orphaned`/`managed` de recursos y el conteo de `<failures>`, y `DRBDIssue` registra `Open`, permitiendo a `DeriveClusterState` detectar sondas obsoletas, ausencia de DC, nodos `unclean`, recursos fallidos/bloqueados y desconexiones DRBD en recursos en uso.
- **Correlación de `job_id` en setup**: `SetupManager.Start` asigna ahora un `job_id` a `SetupStatus` para correlacionar el estado `forming` y los marcadores de transición con la ejecución activa.

### Documentación

- **Validación en lab HA (`docs/runbooks/HA-CLUSTER.md`, `HA-CLUSTER.es.md`)**: añadidas las secciones §10.1–10.4 con resultados de lab para Fase 0 (formación con asistente ×2, fencing SBD por watchdog, ausencia de split-brain, migración de VIP, hard-kill, partición de red y reincorporación), Fase 1 (`pcs host auth` + join sin reinicio de recursos ni filtración de credenciales), Fase 2 (estado `degraded` en vivo, `action_not_allowed` y recuperación) y Fase 3a (rechazo DRBD `storage_redundancy_risk`, retirada ordenada, reintento idempotente y reincorporación de ida y vuelta).
- **Precedencia de configuración (`docs/DOCKER.md`, `docs/runbooks/HA-CLUSTER.md`, `HA-CLUSTER.es.md`)**: documentado que, tras el primer arranque, `server.bind_addr` y `server.port` en `DATA_DIR/config.json` prevalecen sobre las variables de entorno `BIND_ADDR` y `PORT` (siendo `server.incus_enabled` la excepción, inicializada desde `WEBKVM_INCUS_ENABLED` al crear `config.json`).

## [0.1.14] — 2026-11-22

Release de estabilidad: las funcionalidades de la v0.1.13 endurecidas para producción — evacuaciones asíncronas con estado persistido, historial durable de tareas con logs por tarea, correcciones de colisión de programaciones entre nodos y un instalador validado para las familias apt, dnf y pacman.

### Añadido

- **Evacuación asíncrona de nodos**: la evacuación se ejecuta como job en segundo plano (202 + ID de job) con progreso en vivo por VM en el Centro de Tareas, notificación Web Push al completar, cancelación (no se inician nuevas migraciones; la que está en curso nunca se mata) y reanudación (volver a ejecutar evacua las VMs restantes). El registro de evacuación se persiste en `<dataDir>/evacuations.json`, sobrevive a un reinicio del servidor y cierra como `interrupted` en lugar de bloquear la guarda single-flight.
- **Historial y logs de tareas**: los jobs terminales se persisten en `<dataDir>/jobs-history.json` (acotado, deduplicado por ID de job, TTL de 7 días) y sobreviven a un reinicio del servidor. Cada job acumula un log de progreso acotado servido como texto por `GET /api/jobs/{id}/log`; `GET /api/jobs/history` y `GET /api/jobs/stats` (en curso / terminados 24h / fallidos 24h / evacuaciones, filtrados por propietario según RBAC) alimentan la sección "Recientes" con descarga de log por tarea en el Task Drawer (en/es/ca).
- **Puerta de validación HA**: `docs/RELEASING.md` §8 exige ahora un tramo de validación en vivo en verde (GUIDED-VALIDATION contra el lab de 3 nodos, resultados registrados citando el entorno) para cualquier release que toque rutas de código HA; las etiquetas de evidencia del runbook se reconciliaron con los resultados del lab v0.1.12 en ambos idiomas.

### Corregido

- **Colisión de programaciones entre nodos**: las programaciones de energía y snapshots de VMs tienen alcance por nodo (claves compuestas `nodeID/vm` con migración de claves heredadas) y el planificador cron despacha cada acción al nodo propietario — antes dos nodos con una VM del mismo nombre compartían programación, y el cron de un nodo podía encender o apagar la máquina del otro nodo. Las subidas de portada mediante despacho remoto tienen alcance por nodo por el mismo motivo.
- **Instalador `--https=no`**: una reinstalación sobre una configuración preservada mantenía los valores previos de `server.tls_cert`/`tls_key`, por lo que el backend servía HTTPS mientras el health check sondeaba HTTP y hacía rollback de un despliegue correcto. Una instalación explícita en HTTP plano ahora limpia las claves TLS persistidas, el health check deriva su protocolo de la configuración persistida y se advierte cuando `--port` es ignorado por una configuración preservada en lugar de fallar en silencio.
- **Fallback de versión obsoleto**: una compilación sin flags ya no reporta `0.1.12`; el valor por defecto en código fuente es `dev` y las compilaciones de release estampan la versión real.
- **Logs de job vacíos**: los caminos de éxito de `submitJob`/`submitJobWithPool` ahora escriben una línea terminal `completed` para que el endpoint de log no quede vacío al finalizar con éxito.

## [0.1.13] — 2026-11-16

Release de funcionalidades: drenaje seguro de nodos, notificaciones push y SSO OIDC opcional.

### Añadido

- **Drenaje y evacuación de nodos**: los administradores pueden marcar un nodo libvirt en drenaje, bloquear despliegues nuevos, revisar un plan de evacuación por VM y migrar las instancias migrables a un nodo elegido. Las entradas gestionadas por Pacemaker, Incus, con passthrough de GPU o de listados obsoletos se omiten con un motivo.
- **Notificaciones push del navegador**: suscripciones Web Push por usuario con VAPID, service worker, notificación de prueba y avisos al terminar jobs. Se activan desde Account; sin suscripción no hay notificaciones.
- **Login OIDC/SSO**: flujo authorization-code configurado por entorno, con PKCE, state/nonce firmados, validación de firma/emisor/audiencia del ID token, mapeo de roles, auto-provisioning opcional y bloqueo opcional del login local con `admin` como cuenta de emergencia. Las cuentas locales existentes nunca se vinculan automáticamente.
- **Puerta anti-regresión de i18n**: `scripts/check-hardcoded-es.mjs` y CI; se limpiaron los literales españoles de la UI y los fallbacks del backend.

### Corregido

- **Flakes de CI**: el test de paralelismo de federación ahora sincroniza ambas llamadas en vez de exigir 700 ms; el test de cooldown usa una ventana de 30 s para que un runner lento no la agote a mitad. CI anota los tests fallidos y el final del log cuando no hay marcador.
- **Cadenas españolas restantes**: etiquetas de audio de VM, tareas de despliegue, atajos de terminal, inicialización de RAID/discos, montajes de carpetas compartidas, clonado por lotes, comentarios de scripts del App Store y otros literales ahora usan `t()` en en/es/ca.
- **Fallbacks del backend**: auth, cuota, protección de medios, progreso de actualización del host y ayudas del VNC están en inglés; la SPA localiza por código estable.
- **Higiene CodeQL**: el scanner i18n usa enmascarado por líneas en vez de regex de filtrado HTML, resolviendo las cuatro alertas de tooling; los hallazgos del command-runner y del trust-on-first-use de Incus quedan documentados y dismissados como intencionales.

### Cambiado

- **Dirección de escucha por defecto**: las instalaciones nuevas escuchan en `0.0.0.0`, así la UI es accesible desde la LAN sin editar `config.json`. Sin TLS, el backend cae a `127.0.0.1` salvo que se defina `WEBKVM_ALLOW_INSECURE_HTTP=1`; detrás de un proxy TLS, configura `server.bind_addr` como `127.0.0.1`.
- **AUR**: `webkvm-bin` queda documentado como paquete no oficial de un tercero. El `packaging/arch/PKGBUILD` del repo es una referencia para compilar en local; WebKVM no publica ni respalda el paquete AUR.
- **Dependencias**: `github.com/SherClockHolmes/webpush-go v1.4.0`; `github.com/zitadel/oidc/v3` pasa a dependencia directa.

## [0.1.12-fix02] — 2026-11-16

Seguimiento de empaquetado y mantenimiento. El comportamiento de la aplicación no cambia.

### Corregido

- **Verificación del `.deb`**: el paquete se publica como `webkvm_0.1.12.fix02_amd64.deb` y `SHA256SUMS` coincide con el nombre del asset. GitHub convierte `~` en `.` al subirlo, lo que rompía `sha256sum -c` en v0.1.12-fix01.
- **Orden de los paquetes nativos**: Debian genera `0.1.12.fix02` y RPM `0.1.12-1.fix02`, así que actualizan sobre `0.1.12`; las versiones anteriores `~fix01` / `0.fix01` ordenaban por debajo.
- **i18n pendiente de la issue #11**: las etiquetas de modelo de audio de la VM y el texto de la tarea de despliegue usan `t()`; la detección de contraseña incorrecta usa el código estable `invalid_password` en vez de una cadena en español. El barrido completo sigue en la issue #11.
- **Dependencias Go**: `go.opentelemetry.io/otel*` actualizado a `v1.47.0` (PR #13 de Dependabot); no hay aviso de seguridad implicado.

### Añadido

- **Notas de release** de esta versión publicadas desde `docs/releases/0.1.12-fix02.md`.

## [0.1.12-fix01] — 2026-11-16

Seguimiento de seguridad y empaquetado. El comportamiento de la aplicación no cambia.

### Corregido

- **Go 1.26.11**: recompilado con la corrección de `GO-2026-6859` (caída del servidor HTTP/1 por una carrera en `MaxBytesReader`). CI fija 1.26.11; el binario de v0.1.12 ya se compiló con ella.
- **`golang.org/x/crypto`**: actualizado a `v0.58.1-0.20261009181718-2f1f834330b2`, resolviendo `GO-2026-5932` (openpgp sin mantenimiento). WebKVM no llama a ese paquete.
- **Actualizador**: `isNewer` entiende el sufijo `-fixNN`, así que `0.1.12-fix01` se ofrece sobre `0.1.12`. Los binarios 0.1.12 antiguos necesitan un `sudo webkvm-update` manual.
- **CI/CD**: los jobs de release fijan Go 1.26.11; el builder Docker descarga Go 1.26.11.

### Añadido

- **Code scanning**: la configuración por defecto de GitHub cubre Go y JavaScript/TypeScript; se retiró un workflow CodeQL avanzado porque entra en conflicto con ella.
- **Notas de release** publicadas desde `docs/releases/<version>.md`.
- **Tests** para la comparación `-fixNN` del actualizador.

## [0.1.12] — 2026-11-15

### Añadido

- **Actualización selectiva de paquetes del host**: `POST /api/host/updates/upgrade` acepta un body opcional `{packages:[...]}`; la UI añade checkboxes por paquete y la acción "Actualizar seleccionados (N)"; el CLI añade `updates upgrade [pkg...]`. Los nombres se validan contra una forma segura para bloquear inyección de flags.
- **Notificaciones de actualización del host**: el éxito/fallo del upgrade ahora fluye por los canales de notificación (Telegram, Discord, Slack, webhook, etc.) vía `notifyUpgrade`.
- **Actualizaciones programadas del host**: nuevo paquete `hostsched` que persiste una programación cron (`enabled`, `upgrade_cron`, `reboot_after`) en `host-schedule.json`, expuesta vía `GET/PUT /api/host/updates/schedule` y una tarjeta "Programación de actualizaciones" en la pestaña de actualizaciones del host.
- **Reinicio del host en 1 clic**: `POST /api/host/reboot` (admin) tras el aviso de "reinicio requerido", más `settings reboot` en el CLI.
- **Cluster multi-nodo (F3)**: el dashboard ahora opera entre nodos, no solo los sondea. `ListVMs` federa los dominios de cada nodo remoto habilitado (cada uno etiquetado con su `node`), `POST /api/vms` acepta un `node` de destino para desplegar una VM en un hipervisor remoto (admin, solo KVM), y las operaciones de ciclo de vida se enrutan al nodo dueño. El formulario de Nodos prueba libvirt e informa del número de dominios y la disponibilidad de KVM antes de guardar. El modo fácil genera una URI `qemu+ssh`; el avanzado acepta una URI completa. El formulario ofrece un script descargable y una instalación SSH confirmada para nodos apt/dnf/pacman. Las actualizaciones completas de Arch requieren autorización explícita. `POST /api/vms/{id}/migrate` permite migración en vivo con copia opcional de discos, o migración apagada de la definición con `shared_storage=true` (los discos deben estar disponibles en las mismas rutas). La API rechaza nodos deshabilitados y devuelve 501 para operaciones remotas que aún no están enrutadas. El detalle de solo lectura (VM, discos, interfaces, snapshots, logs) también se enruta al nodo remoto, y la página de Nodos muestra CPU y RAM para decidir placement.

### Corregido

- **Actualización del host "Read-only file system"**: la actualización asistida ejecutaba el gestor de paquetes (`apt-get`/`dnf`/`pacman`) dentro del namespace de montaje endurecido del servicio WebKVM, donde `ProtectSystem=full` monta `/etc` en solo-lectura, por lo que `dpkg`/`rpm` fallaban al escribir ficheros de configuración. El gestor de paquetes ahora se ejecuta vía `systemd-run` (una unidad transitoria lanzada desde el namespace de PID 1), escapando del endurecimiento; los hosts Docker y sin systemd usan un proceso hijo directo, que es lo correcto allí. El refresco de repositorios recibió el mismo tratamiento.
- **Códigos de error legibles por máquina en las actualizaciones del host**: el job de actualización ahora expone un `error_code` estable (`host_upgrade_readonly_filesystem`, `host_upgrade_timeout`, `host_upgrade_failed`) en lugar de obligar a los clientes a analizar el texto, y `waitJob` lo propaga al error lanzado.
- **Borrado de snapshots externos con la VM apagada o tras revertir**: el perfil AppArmor de libvirt marca el fichero base del snapshot como solo lectura (`deny ... w`), por lo que el `block-commit` offline fallaba con `EACCES` y sin registro de auditoría. La cadena de discos pasa a ser propiedad del usuario de QEMU y los dominios nuevos llevan una etiqueta AppArmor configurable; `WEBKVM_DISABLE_APPARMOR=0` mantiene la confinación. El borrado reclama el overlay y la VM arranca después tanto en Debian como en Ubuntu. Los dominios existentes se migran en el siguiente arranque, revert o borrado de snapshot, así que una actualización desde la UI no requiere editar el XML a mano.
- **Los recursos inexistentes devuelven 404 en vez de 500**: los handlers de VM, pool, volumen, ISO, snapshot, PCI/USB, carpetas compartidas y plantillas mapean los errores not-found de libvirt de forma central (74 rutas cubiertas por el barrido API en vivo).
- **El PATCH de interfaces de red acepta MAC URL-encoded** (`52%3A54%3A...`), igual que el handler DELETE.
- **Borrado de VMs pausadas o suspendidas**: ahora se destruye el proceso QEMU antes de undefinir el dominio, en vez de dejar un dominio transitorio residente.
- **Internacionalización de la UI**: eliminadas las cadenas fijas en español de AppStore, ImageHub, MultiView, VmList, CronPicker y la tarjeta de discos; `en`, `es` y `ca` vuelven a ser simétricos.

### Seguridad

- **Workaround de AppArmor para snapshots externos**: se añade `<seclabel type='none' model='apparmor'/>` a los dominios definidos por WebKVM en hosts con AppArmor por defecto. QEMU sigue sin privilegios (`libvirt-qemu`) con DAC, seccomp y cgroups; SELinux nunca se desactiva. Ver `SECURITY.md` y `WEBKVM_DISABLE_APPARMOR=0`.

## [0.1.11] — 2026-11-06

### Añadido

- **Aceleración 3D (virgl) para vídeo virtio**, reportada por [@sfs-pra](https://github.com/sfs-pra) en [#9](https://github.com/Slaker19/webkvm/issues/9): la nueva opción `accel_3d` emite `<acceleration accel3d='yes'/>` junto a un renderer `<graphics type='egl-headless'>` validado, permitiendo arrancar compositores Wayland (niri, sway) dentro del invitado. Corrige además el bug de fondo: guardar el tipo de consola borraba **todos** los bloques `<graphics>` y desactivaba la 3D en silencio. Condicionada a las capacidades del host (nodo de render + `egl-headless`), mostrada desactivada con el motivo en caso contrario.
- **Actualizador muestra tag + commit**: `#/status` ahora expone el tag de la última release junto al commit más reciente de `main` (`latest_commit`/`build_commit`), y la actualización en modo `source` compara el commit compilado contra `main` en lugar de asumir siempre que hay actualización.
- **Backup → notificaciones**: el éxito/fallo de los backups ahora fluye por los canales de notificación (Telegram, Discord, Slack, webhook, etc.) vía `Runner.SetAlertFunc`.
- **Apps 1-clic con Docker despliegan como VM**: Pi-hole, AdGuard Home, Vaultwarden, Uptime Kuma, Portainer, Beszel, Home Assistant, Jellyfin y otras pasan a desplegarse como VM KVM (sus scripts requieren docker/systemd, no disponibles en LXC sin privilegios).
- **Suite smoke E2E con Playwright** en `e2e/`: login + 5 rutas verificadas libres de errores de consola, más comprobaciones de estado/versión.

### Corregido

- **Arreglos de almacenamiento/ISO aportados por [@kuanghl](https://github.com/kuanghl) en [#10](https://github.com/Slaker19/webkvm/pull/10)**: límite de subida de ISO de 10 GiB a 50 GiB; los pools creados desde la UI ahora arrancan automáticamente (quedaban inactivos tras reiniciar libvirtd e impedían toda subida); `GetISOs` refresca el pool antes de listar; re-subir un fichero fantasma ya no falla con un 409 permanente (los volúmenes registrados y los referenciados siguen protegidos); los pools sin etiqueta de propósito lo infieren por nombre; la pestaña ISO usa un único desplegable de pools.
- **URL de la imagen openSUSE Leap 16.1** apuntada al build "latest" sin versión (el `Build2.16` fijado había sido retirado y devolvía 404).
- **`exec` → `CommandRunner`** en el despliegue de appliances (`qemu-img` resize/info), completando la migración de testeabilidad ya aplicada a `mdraid`/`zvol`.

## [0.1.10] — 2026-11-01

### Añadido

- **Modo Dual de Vista en VmList**: Alternador entre Vista de Tarjetas y Vista de Tabla compacta empresarial, persistido en preferencias del navegador (`localStorage`).
- **Copiado Rápido de IP en 1 Clic**: Copia instantánea al portapapeles con confirmación visual de `check` y notificación toast, tanto en tarjetas como en tabla sin salir de la lista.
- **Preparación para Clustering (Multi-Nodo)**: Badge de nodo (`vm.node`) en tarjetas y filas de tabla, junto con chips de filtrado dinámico por anfitrión de clúster.
- **Barra Unificada de Filtros Rápidos**: Filtros siempre visibles con contadores en tiempo real por tipo de instancia (Todas, VMs, Contenedores) y estado (En ejecución, Apagadas, Pausadas).
- **Gestión Flexible de Redes Capa 2 y Capa 3**:
  - Creación de switches virtuales puros de Capa 2 sin IP requerida en el anfitrión ni dnsmasq (`sin CIDR`), ideal para routers y firewalls virtualizados (pfSense, OPNsense, VyOS) y entornos zero-trust.
  - Soporte universal para troncales VLAN 802.1Q (`vlan_filtering 1`) en cualquier bridge de Linux, compatible de forma unificada para invitados QEMU/KVM y contenedores Incus/LXC.
  - Selector de modo de primer nivel en `Networks`: Switch Puro L2, Subred Privada L3 (Host-Only), NAT L3 y Bridge Físico Directo con auto-rellenado inteligente.
  - Mapa visual interactivo de topología de red y puertos en `Networks.svelte`, mostrando enlaces físicos del host, estructura de bridges y máquinas virtuales / contenedores conectados.
  - Búsqueda y filtrado rápido en la tabla de redes por nombre, CIDR, modo e interfaz.
- **Vigilante Periódico de Salud SMART en Segundo Plano**:
  - Demonio `smart.Watcher` integrado que realiza barridos periódicos (cada 24 horas) y notifica automáticamente ante fallos inminentes, temperatura crítica (≥60°C) o sectores reasignados (>50) vía el subsistema `notify`.
- **Descarga de Sesión de Terminal**:
  - Exportación directa en 1-clic a archivo `.log` desde la barra de herramientas de `TerminalPanel` tanto en terminales serie de VMs como en consolas del host.

### Corregido y Blindado

- **Aprovisionamiento Fino en Almacenamiento (Sparse)**: Sustitución de `STORAGE_VOL_CREATE_PREALLOC_METADATA` por asignación dispersa estándar (`0`), evitando que `qemu-img` fuerce `preallocation=falloc` y falle con `No space left on device` (ENOSPC).
- **Corrección en Botón de Modo Selección**: Corregido un fallo por el cual un `$effect` cerraba inmediatamente el modo selección al estar vacía la lista de seleccionados.
- **Seguridad y Vulnerabilidades**:
  - Actualización de dependencia Go `golang.org/x/net` a `v0.62.0`, resolviendo GO-2026-6866 y GO-2026-6860.
  - Sobreescritura de `minimatch` a `^11.0.3` en npm, eliminando 13 vulnerabilidades de severidad moderada en la cadena de compilación frontend.

### Seguridad y Blindaje

- **Control de Acceso en Clonación en Lote**: Aplicación de `assertPoolAllowed`, `assertNetworkAllowed` y `assertPoolPurpose` en `POST /api/vms/{id}/batch-clone` para evitar que operadores con acceso restringido clonen máquinas en pools de almacenamiento o bridges de red no autorizados.
- **Protección de Subida de Discos OVA**: Eliminación garantizada de archivos temporales y aborto inmediato con HTTP 400 ante fallos de extracción en `UploadDisk`, impidiendo que discos QCOW2 fraudulentos eludan las inspecciones de seguridad de imágenes.
- **Protección ante Sobrescritura de 2FA**: Verificación obligatoria de la contraseña actual del usuario al reconfigurar o habilitar 2FA si el segundo factor ya se encuentra activo.
- **Mitigación de Tar-Slip en Vzdump de Proxmox**: Sanitización con `filepath.Clean` y bloqueo de tokens `..` en `ImportFromProxmox`, protegiendo la metadata del contenedor de sobrescrituras maliciosas.
- **Protección Recursiva de Discos del Sistema**: Inspección en árbol recursiva (`checkTree`) en `assertNotSystemDisk` para blindar configuraciones complejas de particionado LVM y LUKS frente a borrados accidentales de disco.
- **Protección de Cuentas Privilegiadas en Metadatos**: Bloqueo a operadores no administradores para asignar cuentas privilegiadas del sistema (`root`, `admin`, `system`) en `ci_user`, previniendo tomas de control de cuentas de invitado.

### Cambiado y Refactorizado

- **Refactorización Modular de Diálogos de `VmList`**:
  - Modularización de los diálogos de importación, asignación de grupo e instanciación de plantillas en componentes dedicados bajo `lib/components/vm-list/`.

## [0.1.9] — 2026-10-25

### Añadido

- **Aceleración GPU 1-clic para Incus**:
  - Soporte de aceleración gráfica compartida (`type: gpu`, exponiendo `/dev/dri/renderD128`) sin desvincular la tarjeta del kernel anfitrión, tanto en el asistente de creación (`VmCreate`) como en caliente en la pestaña Hardware (`VmHardwareTab`).
- **Passthrough PCI en Contenedores Incus**:
  - Implementación de `AttachPCIDevice` y `DetachPCIDevice` en `IncusBackend`, y activación de la tarjeta de gestión PCI (`VmPciCard`) para contenedores.
- **Poda de Retención de Backups Bajo Demanda**:
  - Endpoint `POST /api/backup/targets/{id}/prune` y comando CLI `webkvm-cli backup prune <target>`.
  - Botón de acción "Podar" en la vista de destinos de `Backup` para destinos con política de retención configurada.
- **Planificador de VMs Unificado**:
  - Redirección del planificador de encendido/apagado y retención de instantáneas automáticas a través de `compute.Backend`, haciendo que las operaciones programadas funcionen tanto en VMs KVM como en contenedores Incus.
- **Etiquetado 802.1Q VLAN en VM Detail**:
  - Campo de etiqueta VLAN opcional en el modal de añadir interfaz de red en `VmDetail` e insignia visual de VLAN en `VmNetCard`.

### Cambiado y Refactorizado

- **Refactorización Modular de `api/vms.go`**:
  - Descomposición del monolito de 2.216 líneas en 5 submódulos de dominio (`vm_lifecycle.go`, `vm_snapshots.go`, `vm_devices.go`, `vm_clones.go`, `vm_export_import.go`), reduciendo `vms.go` a 494 líneas con 100% de compatibilidad en la API.

## [0.1.8-fix01] — 2026-10-18

### Seguridad y Blindaje

- **Blindaje contra Inyección de Rutas**: Saneamiento estricto con `filepath.Clean` y validación con `safeDiskPathRE` sobre rutas de particiones y dispositivos antes de operaciones en el sistema de archivos en `InitHostDiskDirectory`, resolviendo las alertas de CodeQL #125 y #126.
- **Seguridad en Dependencias**: Actualización de `source-map-js` a 1.2.2 y `postcss-selector-parser` a 7.1.6, resolviendo las alertas de vulnerabilidad de Dependabot.

## [0.1.8] — 2026-10-17

### Añadido

- **Software RAID Nativo por Kernel sysfs:**
  - Formateo directo, montaje persistente systemd y asignación granular de storage pools multicarpetas o de raíz dedicado (`CreateHostRAID`).
  - Descubrimiento de arrays en tiempo real por sysfs (`/sys/block/md*/md`) eliminando sobrecarga de subprocesos.
  - Comprobación y sincronización en vivo (`SyncAction`) y control del ciclo de vida (`StopHostRAID`).
  - Montaje no destructivo de arrays RAID existentes sin formatear (`mode: "mount"`).
- **Descubrimiento Nativo de Redes y Pools:**
  - Desbloqueo de redes de virtualización nativas (`incusbr0`, `virbr0`, etc.) y storage pools por defecto sin filtrado artificial por nombre.
- **Ingesta Ultrarrápida de Helper Scripts:**
  - Descarga e indexación streaming en memoria desde tarball (625 aplicaciones en menos de 1 segundo).
  - Bloqueo exclusivo para administradores y lanzador directo de TUI interactiva en consola.

### Modificado y Refactorizado

- **Arquitectura Frontend:** Descomposición de `frontend/src/routes/Storage.svelte` (de 5.295 líneas a 542 líneas) en 14 componentes modulares en `src/lib/components/storage/`.
- **Arquitectura Backend:** Descomposición del monolito `backend/internal/api/storage.go` (2.003 líneas) en 6 submódulos limpios de dominio.
- **Seguridad y Resiliencia:** Wrapper universal `safeStorage` con fallback en memoria, corrección de fugas de memoria en `Status.svelte`, soporte de `<firmware>` para restauración de backups UEFI.

### Corregido

- **Bucle de login en HTTP plano ([#5](https://github.com/Slaker19/webkvm/issues/5)):** las cookies de sesión/CSRF ya no llevan el flag `Secure` cuando no hay TLS, así el navegador deja de descartar la sesión en instalaciones LAN con `http://` (el dashboard parpadeaba y volvía al login). Un `WEBKVM_COOKIE_SECURE` explícito sigue teniendo prioridad.
- **`webkvm-cli users update`:** el subcomando anunciado en la ayuda ahora existe — cambia contraseña, rol, email o estado activo desde la terminal (`PUT /api/users/{username}`).
- **Autodetección del endpoint local en `webkvm-cli`:** el CLI lee `{DATA_DIR}/config.json` (puerto personalizado, dirección de bind, HTTP o HTTPS) en lugar de asumir `https://127.0.0.1:8080`, reintenta una vez con el otro esquema ante un desajuste HTTPS/HTTP, y trata una IP de bind local a la máquina como local para el acceso admin zero-token.
- **El instalador ya no fuerza el puente NAT `vmbr1` + dnsmasq en modo solo-bridge:** el NAT aislado queda como opt-in (`--network=both` o `WEBKVM_NAT_BRIDGE=1`), cumpliendo el contrato documentado del modo.

## [0.1.7] — 2026-10-11

### Añadido

- **Gestor Visual de Hardware y Passthrough VFIO:**
  - Panel completo de gestión de Hardware y VFIO en Ajustes (`HardwareVfioTab.svelte`) con diagnóstico en tiempo real de IOMMU (Intel VT-d / AMD-Vi, modo de traducción DMA y disponibilidad del módulo del kernel vfio-pci).
  - Visualización interactiva de todos los dispositivos PCI agrupados por grupo IOMMU, con distintivos de estado para controladores, máquinas virtuales asociadas, puentes del sistema y recursos críticos del anfitrión (tarjeta gráfica de arranque, enlace de red primario y controladoras de almacenamiento).
  - Aislamiento y asignación de dispositivos en 1 clic: endpoints `POST /api/host/pci-devices/{address}/bind-vfio` para aislar dispositivos en `vfio-pci` mediante `driver_override` a nivel de kernel y `POST /api/host/pci-devices/{address}/unbind-vfio` para devolverlos al controlador nativo del anfitrión.
  - Validación de seguridad estricta para evitar aislar recursos críticos del host o dispositivos en uso por máquinas virtuales activas.
  - Rollback automatizado de controladores: si el enlace a `vfio-pci` falla, se limpia `driver_override` en sysfs y se fuerza el reprobado de los controladores nativos para evitar dejar dispositivos huérfanos.
- **Gestor de Actualizaciones del Sistema Operativo del Host (APT, DNF, Pacman):**
  - Panel integrado de actualizaciones de paquetes del sistema anfitrión en Ajustes (`HostUpdatesTab.svelte`) compatible con múltiples distribuciones (APT en Debian/Ubuntu, DNF en RHEL/Rocky Linux/Fedora, Pacman en Arch/CachyOS).
  - Endpoints `GET /api/host/updates` para listar paquetes actualizables con detección automática de avisos de seguridad, pestañas por categoría (Todos, Seguridad, Normales, Retenidos) y detección de reinicio pendiente (`/var/run/reboot-required`).
  - Refresco de índices mediante `POST /api/host/updates/refresh` con comprobación previa del binario y exclusión mutua de concurrencia (`isRefreshingHost`).
  - Endpoint de actualización asíncrona `POST /api/host/updates/upgrade` que ejecuta la actualización del sistema en segundo plano con parseo de progreso, extracción de colas de error e integración con el Centro de Tareas global.
- **Compatibilidad Multi-Distribución y Mejoras de Empaquetado:**
  - Soporte nativo y validación completa en Ubuntu 24.04 LTS, Rocky Linux 9.8 y CachyOS / Arch Linux.
  - Rutas de búsqueda dinámicas para firmwares UEFI/OVMF según la distro (`/usr/share/OVMF`, `/usr/share/edk2/ovmf`, `/usr/share/edk2-ovmf/x64`).
  - Instalador autónomo (`packaging/standalone/install.sh`) adaptado para DNF (`iptables-nft`, fallback en `pkg_available`) y detección de binarios precompilados en el mismo directorio.
- **Endurecimiento Exhaustivo de Seguridad (Auditoría):**
  - **Gate A (Confinamiento de Rutas del Host):** Confinamiento estricto vía `internal/fsutil.ConfinePath`, permisos restrictivos (0700/0600), aislamiento de directorios de medios y subidas exclusivas de discos en un solo hilo.
  - **Gate B (Políticas de XML de Dominio):** Validador estricto de esquemas XML y embudo único `DomainDefineXML`, consolas VNC restringidas exclusivamente a loopback (`127.0.0.1`) sin apertura de puertos públicos no autenticados.
  - **Gate C (Seguridad de Imágenes no Confiables):** Validación profunda mediante `imgsafe`, límites de análisis en qemu-img y límites de tamaño y cantidad de archivos en extracción de plantillas OVA.
  - **Seguridad en Autenticación y Sesiones:** Incremento del epoch de sesión al cambiar contraseña, protección contra repetición de códigos TOTP, validación de SignCount en WebAuthn y cabeceras CSP endurecidas (connect-src 'self', nonces para scripts).
  - **Defensa de Red y Anti-SSRF:** Dialers con IP fijada para webhooks y alertas bloqueando 0.0.0.0/8, 198.18.0.0/15, 240.0.0.0/4 y NAT64. Resolución segura de cabeceras X-Forwarded-For de derecha a izquierda.
  - **Aislamiento en Systemd:** Inclusión de `ProtectHostname`, `ProtectClock`, `RestrictRealtime` y restricción de ReadWritePaths en el servicio systemd.
- **Capa Defensiva de Almacenamiento en Navegador:**
  - Nueva utilidad `safeStorage` (`$lib/utils/storage.js`) con fallback transparente a memoria (`MemoryStorage`) ante políticas de almacenamiento restringidas o entornos SSR.

### Cambiado

- **Modularización del Backend (`internal/libvirt`):**
  - Descomposición del archivo monolítico `domain.go` separando subsistemas en módulos especializados:
    - `domain_pci.go`: Formato hexadecimal de direcciones PCI, preflight, enlace VFIO y rollback en sysfs.
    - `domain_usb.go`: Detección de dispositivos USB, filtrado de root hubs y conexión/desconexión en caliente.
    - `domain_shares.go`: Gestión de carpetas compartidas 9p (`<filesystem>`).
- **Optimización de Empaquetado Frontend (Vite / Rollup):**
  - Configuración granular de división de chunks en `vite.config.js`.
  - Reducción del **70%** en el bundle principal `index.js` (de 682 KB a 200 KB / 61 KB gzipped).
  - Aislamiento de módulos pesados en chunks bajo demanda con caché independiente (`app-i18n`, `vendor-ui`, `vendor-lucide`, `vendor-xterm`).
  - Eliminación total de avisos de exceso de tamaño en el empaquetado.

### Corregido

- **Seguimiento Asíncrono de Actualizaciones del Host:**
  - Eliminadas las promesas flotantes no controladas en `HostUpdatesTab.svelte` adoptando `api.waitJob` sincronizado con un timeout operativo de 35 minutos.
- **Generación de Contraseñas en Cloud-Init:**
  - Corregida la emisión de contraseñas vacías en `cloudinit.go` asegurando entropía criptográfica mediante fallback pseudoaleatorio robusto y hashing SHA-512 crypt.
- **Seguridad en Tiempo de Ejecución en Hardware/VFIO:**
  - Acceso seguro al estado de preflight con encadenamiento opcional (`preflight?.`) evitando excepciones `TypeError` durante la inicialización.
- **Cierre Limpio de WebSockets de Consola Serie:**
  - Sustituidos retardos fijos por escucha del canal de contexto `r.Context().Done()` en `console_serial.go` para cancelar rutinas de fondo al desconectarse el cliente.

## [0.1.6] — 2026-10-04

### Añadido

- **Sistema Unificado de Tareas en Segundo Plano y Barras de Progreso:**
  - Integración total de todas las operaciones asíncronas y de larga duración con el Centro de Tareas y Cajón de Tareas global (`TaskCenter.svelte` / `TaskDrawer.svelte`).
  - Nuevo endpoint global `GET /api/jobs` con aislamiento por propietario y control de acceso basado en roles para la consulta en vivo de trabajos.
  - Seguimiento y barras de progreso automáticas en clonado de máquinas virtuales y por lotes, instantáneas (snapshots), migración de almacenamiento y discos, creación de VMs y contenedores, despliegue de aplicaciones, inicialización y borrado seguro de discos, creación de arreglos RAID y gestión de pools ZFS.
- **Gestión de Enlaces Redundantes (Bonds) y Persistencia Atómica en Netplan:**
  - Creación automatizada de enlaces de red de Nivel 2 (`balance-rr`, `active-backup`, `802.3ad`, etc.) con persistencia atómica en `/etc/netplan/60-webkvm-bonds.yaml`, validación previa (`netplan generate`) y aplicación segura (`netplan apply`).
  - Endpoint dedicado `DELETE /api/host/bonds/{name}` para la eliminación segura de bonds y liberación de interfaces esclavas.
  - Protección de enlaces principales (uplinks) permitiendo el aislamiento seguro de tarjetas secundarias protegiendo la conexión de red del anfitrión.
- **Canales Nativos de Notificación Ntfy y Gotify:**
  - Integración nativa con Ntfy (`ntfy.sh` o servidor autoalojado) con URLs personalizables, enrutamiento por topics, tokens de autorización Bearer opcionales y mapeo automático de prioridades y emojis según la severidad (`info`, `warning`, `critical`).
  - Integración nativa con el servidor de notificaciones push Gotify con autenticación mediante Application Token y niveles numéricos de prioridad.
  - Tarjetas de configuración interactivas en Ajustes > Notificaciones con indicadores de estado en tiempo real y almacenamiento protegido de credenciales.
  - Transporte HTTP de bajo consumo sin fugas de conexiones (`DisableKeepAlives: true`), garantizando el cierre inmediato de los bucles de red tras la entrega.
- **Defensa Perimetral Avanzada y Security Jail (SSH, Whitelist y Jails Personalizados):**
  - Jail de protección contra fuerza bruta SSH en el anfitrión: supervisión en tiempo real de journals de systemd y logs de autenticación para aislar atacantes a nivel kernel (`nftables`).
  - Gestión de Whitelist de subredes CIDR e IPs: configuración de redes exentas de bloqueos con desbaneo automático al añadirse y persistencia en `jail.json`.
  - Baneo manual de IPs: capacidad de aislar manualmente cualquier IP maliciosa con motivo, duración y origen asignables.
  - Jails personalizados: definición de perfiles de protección propios con umbrales de fallos, ventanas temporales y duraciones de baneo configurables.
  - Interfaz de administración con 3 subpestañas en Ajustes > Security Jail con telemetría en tiempo real e internacionalización completa (ES, EN, CA).
- **Dashboard Oficial de Grafana (`webkvm-overview.json`):**
  - Panel visual oscuro preconfigurado para Grafana con telemetría del host, métricas de instancias y storage pools.
  - Paneles de estado en tiempo real, indicadores gauge de CPU/RAM/Disco y series temporales históricas para vCPUs, RAM asignada y consumida, I/O de disco y tráfico de red por instancia.
  - Ocupación de storage pools con visualización de asignación vs capacidad y umbrales de advertencia.
  - Endpoint dedicado `GET /api/metrics/grafana-dashboard` y descarga directa en un clic desde Ajustes > Métricas.
- **Reglas de Alerta para Prometheus y Alertmanager (`webkvm-alerts.yml`):**
  - Reglas estándar para Alertmanager que supervisan disponibilidad del demonio (`WebKVMDown`), saturación de CPU/RAM/disco del anfitrión, saturación de pools de almacenamiento (>85%) y picos sostenidos de vCPU en instancias.
  - Endpoint dedicado `GET /api/metrics/alert-rules` con botones de descarga y copia rápida desde la interfaz.
- **Internacionalización Completa (i18n):**
  - Traducciones simétricas y completas en Español, Inglés y Catalán para todas las nuevas opciones de Ntfy, Gotify, Dashboard de Grafana y reglas de Alertmanager.

## [0.1.5] — 2026-10-03

### Añadido

- **Exportador Nativo de Métricas Prometheus / OpenMetrics (`/metrics` y `/api/metrics/prometheus`):**
  - Endpoints estándar en formato texto Prometheus que exponen la telemetría operativa completa del sistema.
  - Metadatos del proceso y versión instalada (`webkvm_info`, `webkvm_up`).
  - Métricas del anfitrión (uso de CPU %, memoria RAM total/usada/libre en bytes, capacidad y ocupación de disco, tasas de red de subida y bajada, y tiempo de actividad del sistema).
  - Agregados de máquinas y contenedores por estado y telemetría por instancia (`webkvm_vms_total`, `webkvm_vms_state`, `webkvm_vm_status`, `webkvm_vm_vcpus`, `webkvm_vm_cpu_usage_percent`, `webkvm_vm_memory_allocated_bytes`, `webkvm_vm_memory_used_bytes`, `webkvm_vm_disk_size_bytes`, `webkvm_vm_uptime_seconds`, y tasas de I/O de disco y ancho de banda de red en vivo).
  - Métricas de storage pools (capacidad, asignación, disponibilidad y estado activo por pool).
- **Seguridad y Autenticación Flexible para Scrapers:**
  - Soporte nativo para encabezado estándar `Authorization: Bearer <token>` y parámetro URL `?token=` (compatible con tokens de API y credenciales de sesión).
  - Parámetro de configuración en caliente `metrics.allow_unauthenticated` para permitir scraping sin autenticación en redes privadas y LANs de confianza.
  - Parámetro de configuración en caliente `metrics.prometheus_enabled` para activar o pausar el endpoint según requerimientos del operador.
- **Asistente de Integración y Scraping en la Interfaz Web:**
  - Nueva tarjeta informativa de Prometheus en los Ajustes dentro de la sección de Métricas.
  - Copia rápida en un clic de la URL directa del endpoint `/metrics` y del bloque de configuración YAML para `prometheus.yml`.
  - Internacionalización completa y simétrica en Español, Inglés y Catalán.

## [0.1.4] — 2026-10-03

### Añadido

- **Construcción Multi-Stage en Contenedor y Diagnósticos de Inicio:**
  - `Dockerfile` multi-stage con compilación aislada del frontend Svelte (Node 22 slim) y del backend Go 1.26 con CGO y cabeceras libvirt en Ubuntu 24.04, garantizando paridad binaria y compatibilidad de bibliotecas `glibc` con independencia de la máquina anfitriona.
  - Optimización de caché de capas para reconstrucciones ultrarrápidas (~15 segundos).
  - Diagnósticos _pre-flight_ en `docker-entrypoint.sh` comprobando la presencia del socket libvirt, aceleración por hardware KVM (`/dev/kvm`) y el módulo del kernel ZFS (`/dev/zfs`).
  - Integración de comprobación de salud (`HEALTHCHECK`) y configuración de paridad (`pid: host`, unidades systemd, `/dev:rslave`).
- **Ajuste Dinámico de Memoria en Caliente (_Live Memory Ballooning_):**
  - Modificación dinámica de la memoria de máquinas virtuales en ejecución (`SetMemoryFlags` con `DOMAIN_MEM_LIVE`) a través de la API sin requerir apagado o reinicio de la instancia.
  - Indicador visual en los ajustes de configuración de la VM avisando cuando el ajuste en caliente está disponible en instancias en ejecución.
- **Alertas Proactivas de Degradación de Almacenamiento:**
  - Motor `AlertEngine` ampliado para supervisar atributos de salud S.M.A.R.T., sectores pendientes no corregibles y alertas críticas de hardware en unidades NVMe (`CriticalWarning`).
  - Generación automática de alertas críticas ante pools ZFS en estado degradado o dañado (`DEGRADED`, `FAULTED`, `UNAVAIL`).
  - Detección automática en `/proc/mdstat` ante arreglos Software RAID (`mdadm`) corriendo en estado degradado con discos ausentes.
  - Refinado semáforo visual de estado de pools ZFS distinguiendo `ONLINE`, `DEGRADED` y `FAULTED`/`UNAVAIL`.
- **Internacionalización Completa (i18n):**
  - Soporte multiidioma íntegro (Español, Inglés y Catalán) para los componentes recién incorporados: modal de telemetría S.M.A.R.T. (`SmartModal`), pestaña de aislamiento NetGuard Jail (`SecurityJailTab`) y asistente de clonación masiva (`BatchCloneModal`).

### Corregido

- **Resolución de Dispositivos ZFS ZVol en Contenedores:**
  - Añadido bucle de reintento y sincronización adaptativa con `udevadm settle` en `zvol.Resolve()` para localizar de manera fiable los nodos de bloque `/dev/zvol` creados asíncronamente en entornos con Docker.
- **Compatibilidad de Dispositivos de Arranque de VM:**
  - Aceptación y mapeo correcto en el esquema XML de dominios libvirt de `"hd"` y `"disk"` como tipos de dispositivo de arranque válidos.
- **Análisis Estático y Asignación de Slices (CodeQL):**
  - Neutralizada la alerta de severidad alta por propagación de datos en el clonador por lotes redimensionando dinámicamente con `var cloned []models.VM`.

## [0.1.3] — 2026-10-01

### Añadido

- **Consola SPICE y Proxy Streaming:**
  - Cliente web nativo SPICE (`spice.mjs`) con autoescalado fluido para ajuste total al viewport preservando aspect ratio y soporte de redimensionamiento dinámico con agente SPICE (`VD_AGENT_MONITORS_CONFIG`).
  - Mapeo de hardware Scancode Set 1 tanto en teclado físico como en teclado virtual (distribuciones ES ISO y US ANSI) con filtrado de Ctrl sintético por `AltGr` y cobertura de teclas extendidas (`º`, `\`, `ç`, `ñ`, `< >`, acentos).
  - Normalización precisa de coordenadas de ratón relativas y absolutas vía `getBoundingClientRect()`.
  - Proxy WebSocket bidireccional de alto rendimiento para SPICE con latidos ping/pong y prevención de fuga de goroutines.
- **Telemetría y Diagnóstico S.M.A.R.T.:**
  - Monitorización paralela en segundo plano de discos físicos con `smartctl`, visualizando atributos S.M.A.R.T., temperaturas, horas de uso, sectores reasignados y registros de error en un modal dedicado.
- **Aislamiento de Seguridad NetGuard Jail:**
  - Módulo de protección ante ataques de fuerza bruta y listas negras de aislamiento de IPs con desbloqueo automatizado e inspección en tiempo real (`SecurityJailTab.svelte`).
- **Clonación Masiva de Máquinas Virtuales:**
  - Asistente de clonación múltiple para replicar VMs rápidamente con prefijos de nombre personalizados e indexación secuencial.

### Corregido

- **Resolución de Dispositivos ZFS ZVol en Contenedores:**
  - Añadido bucle de reintento y sincronización adaptativa con `udevadm settle` en `zvol.Resolve()` para localizar de manera fiable los nodos de bloque `/dev/zvol` creados asíncronamente en entornos con Docker.
- **Despliegue Cloud-Init en Pools de Discos y Compatibilidad Gráfica:**
  - Corregido el fallo silencioso y rechazo 400 (`purpose "disk", expected "container"`) al desplegar VMs Cloud-Init en pools libvirt como `webkvm-disks`, asegurando el parámetro `type: "vm"` en la carga del asistente.
  - Añadida compatibilidad con el estado de finalización `"completed"` en el rastreador de trabajos (`waitJob`), resolviendo bloqueos infinitos de espera en la interfaz web tras la creación de instancias.
  - Degradación segura automática a gráficos VNC (`resolveGraphicsType`) cuando la versión del binario QEMU del host (como QEMU 10) no tiene soporte compilado de gráficos SPICE.
  - Corrección de la longitud de contraseña autogenerada en el modal de despliegue de la tienda de aplicaciones para ajustarse a los límites de Cloud-Init (entre 6 y 12 caracteres).
- **Selector de Idiomas en Barra Lateral Compacta y Flotante:**
  - Corregido el bucle de parpadeo, desajuste y cierre involuntario del desplegable de idiomas al abrirlo en modos compacto (_rail_) y autoexpandible (_hover_).
  - La barra lateral retiene su visibilidad expandida mientras cualquier menú flotante esté abierto y evita cierres por pérdida de foco.
  - En modo compacto (_rail_), el desplegable abre hacia la derecha (`side="right"`, `align="end"`), evitando el recorte fuera de la pantalla a la izquierda.
  - Eliminada la restricción de ancho forzado a nivel de ancla en los componentes primitivos de menú desplegable de Tailwind v4.

## [0.1.2-fix2] — 2026-09-30

### Corregido

- **Desduplicación y Cálculo de Capacidad en Pools de Almacenamiento:**
  - Añadida la resolución del `DeviceID` (`st_dev`) en los pools de almacenamiento de Incus en `IncusBackend.ListStoragePools()` y `CreateStoragePool()`.
  - Evitada la suma duplicada de capacidad y espacio usado en sistemas de archivos compartidos entre pools de KVM e Incus en el host.

## [0.1.2-fix1] — 2026-09-30

### Seguridad

- **Blindaje contra Path Injection:**
  - Reforzada la validación y sanitización de rutas en `zvol.Resolve` y `mdraid.ensureDeviceNode` mediante `filepath.Clean`, límites de prefijo explícitos y comprobaciones regex localizadas.
- **Actualización de Dependencias Vulnerables:**
  - Corregidas las alertas de Dependabot (CVE-2026-102277 / GHSA-q2hr-2g5m-vwhr) fijando las versiones parcheadas de `brace-expansion` (`1.1.21` y `5.0.12`) mediante _overrides_ de npm en las herramientas de desarrollo del frontend.

## [0.1.2] — 2026-09-30

### Añadido

- **Pools de Almacenamiento ZFS y ZVols:**
  - Gestión integral de pools de almacenamiento ZFS con soporte para topologías stripe, mirror, raidz1 y raidz2.
  - Creación y ciclo de vida de volúmenes de bloques crudos (ZVols) con aprovisionamiento fino (_sparse_) para conexión nativa directa a VMs.
  - Endpoints REST dedicados: `GET /api/host/zpools`, `POST /api/host/zpools`, `GET /api/host/zvols`, `POST /api/host/zvols` y `DELETE /api/host/zvols/{name}`.
  - Pestaña de gestión ZFS dedicada en la vista de Almacenamiento con asistentes para creación de pools y volúmenes.
- **Software RAID en Linux (`mdadm`):**
  - Creación y gestión de arrays software RAID soportando niveles 0, 1, 5, 6 y 10.
  - Persistencia automática en `/etc/mdadm/mdadm.conf` y validaciones de seguridad de discos y puntos de montaje.
  - Endpoint REST dedicado: `POST /api/host/raid`.
  - Asistente interactivo de creación de arrays RAID en la vista de Almacenamiento.
- **Filtrado de Discos del Sistema Anfitrión:**
  - Exclusión automática de dispositivos loop correspondientes a squashfs, iso9660 y paquetes snap en el listado de discos físicos.
  - Reconocimiento y soporte para dispositivos de bloques `/dev/md*`.
- **Hardware de VM en vivo y ballooning:**
  - Soporte de límite inferior de ballooning de memoria (`min_ram_mb`) para recuperación dinámica con suelo garantizado.
  - Soporte de IOThreads dedicados (`iothreads`) para controladores de almacenamiento VirtIO-SCSI y concurrencia de bucle de eventos.
- **Configuración de Red Cloud-Init y Redes Directas:**
  - Configuración de redes directas (puente Linux) con soporte de IP/Subred (CIDR) estática, puerta de enlace predeterminada y servidores DNS (primario y secundario opcional).
  - Configuración de IPv4/IPv6 estática (CIDR), puerta de enlace y DNS en semillas NoCloud de Cloud-Init.
  - Selector visual interactivo en asistentes de creación y edición entre modos DHCP e IP Estática.
- **Extensiones del agente QEMU:**
  - Endpoint de API para TRIM de sistemas de archivos (`fstrim`) en `POST /api/vms/{id}/guest/fstrim` y botón en la pestaña de Convidat/SO.
  - Telemetría de sesiones/usuarios activos en el huésped (`guest-get-users`) y zona horaria (`guest-get-timezone`).

### Corregido

- **Compatibilidad con Netplan y NetworkManager en scripts de instalación:**
  - Priorización de Netplan como capa declarativa principal en sistemas modernos Ubuntu/Debian, evitando colisiones de unidades efímeras de red.
  - Corrección de la creación de puentes en NetworkManager usando UUIDs de conexión para evitar fallos por nombres de conexión con espacios (`Wired connection 1`).
  - Creación explícita del perfil de esclavo del puente (`nmcli con add type ethernet master ...`) en modo NetworkManager para garantizar la persistencia del enlace tras reinicios.
  - Filtrado de servidores DNS IPv6 en la detección estática de IPv4 para evitar perfiles de conexión inválidos rechazados por NetworkManager.
  - Desactivación de `systemd-networkd` cuando NetworkManager es el renderizador activo de Netplan, eliminando bloqueos en `*-wait-online.service` durante el arranque.
  - Bucle de sondeo asíncrono en la creación de puentes para esperar de forma fiable su registro en sysfs.

## [0.1.1] — 2026-09-29

### Añadido

- **Autoactualización desde la aplicación:**
  - Soporte de actualización automática mediante `POST /api/system/update` y `/#/status`.
  - Detección automática del modo de actualización: **release** (descarga e instala binarios oficiales verificados de GitHub) o **source** (actualiza el checkout git y recompila frontend y backend).
  - Verificación criptográfica con `SHA256SUMS` y política _fail-closed_ antes de ejecutar instaladores con privilegios root.
  - Ejecución en unidad transitoria de systemd (`systemd-run`) para aislar el updater del cgroup principal durante las paradas y reinicios del servicio.
  - Bloqueo de concurrencia mediante `flock` sobre `/run/webkvm-update.lock`.
  - Despliegue atómico con copia previa y recuperación automática (_rollback_) si falla el chequeo de salud.
  - Detección dinámica del puerto del servicio desde `config.json` y el entorno de systemd.
  - Controles en la interfaz de usuario, modales de confirmación y traducciones completas en español, inglés y catalán.

## [0.1.0] — 2026-09-29

### Añadido

- **Cadenas de copias de seguridad incrementales:**
  - Copias incrementales en modo push de libvirt con seguimiento de disco mediante `CheckpointEntry`.
  - Soporte para checkpoints multidisco con mapeo `DiskFiles` para evitar problemas de rebase entre dispositivos.
  - Restauración en directorio de destino para evitar errores `EXDEV` entre sistemas de archivos montados.
  - Política de retención adaptada que protege las cadenas de copias incrementales durante el purgado.
  - Compatibilidad con pools de almacenamiento externos para listados `.qcow2` en SFTP, S3 y carpetas locales.

### Corregido

- Sanitización de rutas de pools de almacenamiento y destinos para resolver alertas de seguridad.
- Análisis de XML multidisco en dominios libvirt y exclusión de dispositivos CD-ROM durante los backups.

---

## [0.0.1] — 2026-09-26

Primera versión pública de WebKVM: un panel web autoalojado (un único
binario Go con el frontend Svelte embebido) para gestionar un host de
virtualización Linux.

### Añadido

- **Máquinas virtuales KVM/QEMU vía libvirt:** creación, clonado, edición de
  hardware, consola VNC/serie en el navegador, snapshots, discos y
  migración de almacenamiento.
- **Contenedores Incus/LXC** (módulo opcional) gestionados desde la misma
  interfaz que las VMs, incluido el catálogo de imágenes Incus. Los
  contenedores eligen su pool de almacenamiento al crearse y pueden
  moverse después entre pools de propósito `container`: el rootfs y sus
  snapshots se reubican con la migración nativa de Incus, con la
  instancia parada.
- **Almacenamiento:** pools locales y de red (NFS/SMB) con propósitos
  (`disk`, `container`, `iso`, `backup`, `template`), inspección de discos
  físicos y un almacén multimedia único para ISOs e imágenes.
- **Redes:** puentes, redes NAT/aisladas y redes L2 unificadas estilo
  Proxmox, con cortafuegos por VM.
- **Copias de seguridad** programadas y bajo demanda, con restauración e
  importación/exportación en formato vzdump de Proxmox para contenedores.
- **Plantillas** de VM y contenedor, con un interruptor por plantilla
  «compartir con todos los usuarios» reservado a administradores: una
  plantilla compartida la puede listar e instanciar cualquier usuario
  sin importar propietario, grupo ni etiquetas, y cada instanciación
  copia su disco completo.
- **Usuarios, roles y cuotas:** RBAC con ACL por recurso, cuotas de
  recursos, 2FA/TOTP, tokens de API y registro de auditoría.
- **Cloud-init** para la configuración inicial de invitados (usuarios,
  claves SSH, red, paquetes).
- **Tienda de aplicaciones:** appliances y _helper scripts_ listos para
  desplegar, y catálogo de imágenes cloud oficiales.
- **Passthrough PCI y USB** con comprobación previa de IOMMU/VFIO.
- **Interfaz en tres idiomas:** inglés, español y catalán.
- **Instalación:** instalador standalone multidistro (apt/dnf/pacman) con
  HTTPS autofirmado y _rollback_, imagen Docker, paquetes deb/rpm y un
  cliente de línea de comandos (`webkvm-cli`).

---

[0.1.23-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.23-fix01
[0.1.11]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.11
[0.1.12]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12
[0.1.19]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.19
[0.1.18-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.18-fix01
[0.1.18]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.18
[0.1.17-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.17-fix01
[0.1.16-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.16-fix01
[0.1.16]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.16
[0.1.15]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.15
[0.1.14]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.14
[0.1.9]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.9
[0.1.8-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.8-fix01
[0.1.8]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.8
[0.1.7]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.7
[0.1.6]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.6
[0.1.5]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.5
[0.1.13]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.13
[0.1.12-fix02]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12-fix02
[0.1.12-fix01]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.12-fix01
[0.1.10]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.10
[0.1.4]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.4
[0.1.3]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.3
[0.1.2-fix2]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2-fix2
[0.1.2-fix1]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2-fix1
[0.1.2]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.2
[0.1.1]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.1
[0.1.0]: https://github.com/Slaker19/webkvm/releases/tag/v0.1.0
[0.0.1]: https://github.com/Slaker19/webkvm/releases/tag/v0.0.1
