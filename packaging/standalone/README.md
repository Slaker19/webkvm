# Instalador standalone

Este directorio instala `webkvm` como gestor independiente en **Debian/Ubuntu (apt)**,
**Fedora/RHEL (dnf)** y **Arch (pacman)**.

## Instalación desde cero (one-liner)

```bash
curl -fsSL https://raw.githubusercontent.com/Slaker19/webkvm/main/scripts/install-webkvm.sh | sudo bash
```

El script clona el repositorio, detecta la distro, instala las dependencias **runtime**
(libvirt, QEMU, OVMF, swtpm), despliega el **binario precompilado** (que embebe el
frontend) e instala el servicio systemd. El servidor **nunca compila**: no necesita Go,
Node ni toolchain. Genera un certificado TLS auto-firmado y verifica el servicio. **No crea
ninguna red** si no se pide: con `--network=`, con `NETWORK_MODE` o en el menú.

Pregunta si hay una terminal, también con el one-liner. Con `--yes`, o sin terminal, usa los
valores por defecto. Todo se puede dar con flags (`./install.sh --help`) o con variables.

## Cómo se obtiene el binario

El binario embebe el frontend: es el único artefacto que el servidor necesita. Se
compila **una sola vez** en una máquina de desarrollo (o en el CI) y se publica:

```bash
make binary   # backend/webkvm
make dist     # dist/webkvm-<version>.tar.gz con binario + instalador + scripts + SHA256SUMS
```

En el servidor:

```bash
sudo WEBKVM_BINARY=backend/webkvm ./install.sh
# o con URL + checksum:
sudo WEBKVM_BINARY_URL=https://host/webkvm WEBKVM_BINARY_SHA256=<sha256> ./install.sh
```

El instalador **no instala Go/Node ni compila** en el servidor: requiere que le pases el
binario (`WEBKVM_BINARY`), una URL+checksum (`WEBKVM_BINARY_URL`), o un binario ya
presente en `backend/webkvm` dentro del checkout.

## Paquetes nativos (.deb / .rpm / Arch)

Cada release publica, además del tarball, paquetes construidos con
`packaging/nfpm.{deb,rpm}.yaml` (la etiqueta git sigue siendo `v0.0.1`;
el mapeo es `deb 0.0.1` / `rpm 0.0.1-1`, sin sufijo de prerelease, así que
no hace falta tilde ni guion):

```bash
make deb   # dist/webkvm_*_amd64.deb  (Debian/Ubuntu)
make rpm   # dist/webkvm-*.x86_64.rpm (Fedora/RHEL)
```

```bash
sudo apt install ./webkvm_*_amd64.deb   # Debian/Ubuntu
sudo dnf install ./webkvm-*.rpm         # Fedora/RHEL
```

Nota: verifica siempre que el hash del asset descargado coincide con
`SHA256SUMS` antes de instalar como root.

El paquete instala `/usr/local/bin/webkvm{,-cli}`, el unit systemd y
`/etc/default/webkvm` (conffile con overrides), crea `/opt/webkvm` y, solo
en instalación nueva, además cablea el host: habilita y arranca libvirtd
(o virtqemud+sockets), genera un certificado autofirmado en
`/opt/webkvm/certs/` y lo persiste en `server.tls_*` (la UI queda en
**HTTPS** con la IP LAN detectada), e inicializa Incus si está presente
(subuid + `admin init` con un pool y sin red + nesting; nunca fatal). El mensaje final
muestra el estado real (esquema, libvirt, incus, ruta del password inicial)
y la checklist restante: las redes (en el panel, o con `sudo
/usr/share/webkvm/setup-network.sh --nat` o `--bridge --apply`; el paquete
**nunca** crea ninguna) y abrir el TCP 8080. Verificado en VM Ubuntu
26.04 virgen: install limpio, reinstall (no re-siembra ni regenera el
cert) y UI+login operativos. En upgrade los datos se conservan siempre.
`apt remove` y `rpm -e` conservan `/opt/webkvm`. `apt purge` borra la
configuración, los usuarios y las claves, y conserva los discos de las VMs
y las copias; si hay algo montado dentro, no borra nada.

Arch: descarga `PKGBUILD` y `webkvm-bin.install` de la release y ejecuta
`makepkg -si` (el `packaging/arch/PKGBUILD` del repositorio lleva un checksum de
relleno); el unit va a `/usr/lib/systemd/system` como manda Arch.

## Modo interactivo

En una terminal, el instalador pregunta:

1. **Puerto** (8080) y **bind address** (0.0.0.0).
2. **HTTPS** con certificado auto-firmado (recomendado) — el backend sirve TLS
   directamente; el certificado se puede descargar desde `https://IP:PUERTO/api/system/cert`.
3. **Dominio público** (opcional): si resuelve al servidor, se obtiene un certificado
   **Let's Encrypt automático** (autocert, con renovación); si no puede validarse,
   se cae al auto-firmado con ese dominio en el SAN.
4. **Contraseña inicial** de `admin` (o una aleatoria) y si se instala **Incus**.
5. **Redes**: ninguna (por defecto) / `vmbr0` / `vmbr1` / las dos. `vmbr0` es un puente en
   la tarjeta del host: las instancias tienen IP de la LAN. `vmbr1` es una red privada
   (`100.0.0.0/24`) con salida a Internet por el host. Una tarjeta WiFi no puede ir en un puente.

Al final enseña el plan y pide confirmación.

### OpenMediaVault

OpenMediaVault gestiona la red de su host. El instalador lo detecta y no crea `vmbr0` ni `br0`
aunque se pidan: usa el puente que ya haya o explica los pasos para crearlo en su web
(Red > Interfaces). `vmbr1` sí se puede crear.

### Qué cambia en el host al pedir `vmbr0`

`scripts/setup-network.sh` escribe el puente en lo que configure la tarjeta: netplan,
NetworkManager, systemd-networkd o `/etc/network/interfaces`. Las otras tarjetas, las IP extra,
las rutas y la MAC se conservan. Si el router no responde por `vmbr0`, deja la red como estaba.

## Variables

- `WEBKVM_DATA_DIR`: `/opt/webkvm`.
- `WEBKVM_PREFIX`: `/usr/local`.
- `WEBKVM_BIND_ADDR`: `0.0.0.0` en instalación nueva. Con HTTPS desactivado, el backend cae a `127.0.0.1` salvo que uses `WEBKVM_ALLOW_INSECURE_HTTP=1` (solo lab).
- `WEBKVM_PORT`: `8080` por defecto.
- `WEBKVM_BINARY`: ruta a binario local.
- `WEBKVM_BINARY_URL`: URL HTTPS del binario (con `WEBKVM_BINARY_SHA256` obligatorio).
- `WEBKVM_HTTPS=yes|no`: habilita HTTPS auto-firmado.
- `WEBKVM_TLS_DOMAIN`: dominio público opcional (Let's Encrypt automático).
- `NETWORK_MODE=none|bridge|nat|both`: redes que se crean (por defecto `none`).
- `BRIDGE_DHCP`, `BRIDGE_STATIC_IP`, `BRIDGE_STATIC_GW`, `BRIDGE_STATIC_DNS`:
  dirección de `vmbr0` (por defecto, la que tiene ahora la tarjeta, como estática).
- `WEBKVM_NONINTERACTIVE=1`: no pregunta, usa defaults.
- `WEBKVM_SERVICE`: nombre del unit systemd (por defecto `webkvm.service`).
- `WEBKVM_INSTALL_REPO` / `WEBKVM_INSTALL_BRANCH`: en `scripts/install-webkvm.sh`.

## Comportamiento

- Preflight accionable: KVM (`/dev/kvm` + cómo activarlo), amd64, RAM ≥2 GB, disco
  ≥5 GiB, red y systemd.
- Instala libvirt, QEMU, OVMF y swtpm vía apt/dnf/pacman.
- Despliega el binario precompilado (nunca compila en el servidor).
- Escribe `server.bind_addr`, `server.port` y `server.tls_*` en `config.json` **antes** del
  primer arranque para que el servicio use el puerto/TLS pedidos desde el inicio.
- Conserva la configuración persistente en actualizaciones.
- Copia binario y unit anterior; restaura si el health-check falla.
- Comprueba `/api/health` (también por HTTPS) y libvirt al final.

## Rutas

- Binario: `/usr/local/bin/webkvm`.
- Datos: `/opt/webkvm`.
- Certificado TLS: `/opt/webkvm/certs/webkvm.crt` (+ `.key`).
- Unit: `/etc/systemd/system/webkvm.service`.
- Logs: `/opt/webkvm/logs/backend.log` y journald. El de la instalación: `/var/log/webkvm-install.log`.
- Contraseña inicial: `/opt/webkvm/admin-password.initial`.

## Desinstalar

```bash
sudo ./uninstall.sh                    # conserva datos y redes
sudo PURGE_NETWORKS=1 ./uninstall.sh   # quita las redes que creó WebKVM y sus reglas de firewall
sudo PURGE_DATA=1 ./uninstall.sh       # borra /opt/webkvm, con los discos
```

El puente que tiene la dirección del host y los que no creó WebKVM se quedan.

Conserva los datos por defecto. Para borrar todo:

```bash
sudo PURGE_DATA=1 ./uninstall.sh
```

## Validación

```bash
systemctl is-active webkvm
curl -kfsS https://127.0.0.1:8080/api/health
virsh -c qemu:///system pool-list --all
```

## Seguridad

Cambia inmediatamente la contraseña inicial (`/opt/webkvm/admin-password.initial`). Con
HTTPS auto-firmado, descarga el certificado desde `/api/system/cert` e instálalo como
confiable para eliminar el aviso del navegador. En producción conviene `WEBKVM_BIND_ADDR=127.0.0.1`
detrás de un reverse proxy si ya tienes uno.

El instalador no acepta URLs HTTP para binarios y no compila código remoto implícito.

## Actualizaciones

Ejecuta de nuevo el instalador con un binario nuevo. No se sobrescribe `config.json`
existente, por lo que los ajustes de la UI se mantienen.

Si falla el arranque:

```bash
systemctl status webkvm
journalctl -u webkvm -n 100 --no-pager
```

## Limitaciones conocidas

- El binario debe compilarse antes (en una máquina de desarrollo o en el CI) y pasarse al
  servidor con `WEBKVM_BINARY`, `WEBKVM_BINARY_URL`+`WEBKVM_BINARY_SHA256`, o dejarse en
  `backend/webkvm`. El servidor no compila por diseño (para minimizar fallos).
- La publicación de binarios y sus checksums debe gestionarse por el pipeline de releases
  del proyecto.

## Licencia

Doble licencia **AGPLv3 (uso no comercial/comunidad) o Licencia Comercial (pago)**.
Ver `LICENSE.md` en la raíz del repositorio.