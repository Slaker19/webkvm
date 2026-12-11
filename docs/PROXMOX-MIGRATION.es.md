# Migrar invitados desde Proxmox VE

WebKVM puede extraer una VM QEMU o un contenedor LXC de un nodo Proxmox VE y
crearla en local. La transferencia la hace el servidor, así que el archivo nunca
pasa por el navegador.

## Cómo funciona

| Paso | Dónde | Qué |
|---|---|---|
| Inventario y configuración | API de Proxmox, token | `GET /cluster/resources`, `GET /nodes/{node}/{qemu,lxc}/{vmid}/config` |
| Copia | SSH | `vzdump --dumpdir <tmp> --compress zstd` |
| Extracción de la VM | SSH | `vma extract` y luego `qemu-img convert -O qcow2` por disco |
| Transferencia | SSH/SFTP | los qcow2, uno a uno |
| Transferencia del contenedor | SSH/SFTP | el `vzdump-lxc-*.tar.zst` tal cual |
| Importación | WebKVM | `ImportDomain` (la misma ruta que una restauración nativa) |

La API de Proxmox no tiene ningún endpoint que entregue un archivo de copia, y
por eso los bytes viajan por SSH.

## Conectar un nodo (la forma fácil)

**Migración**, en el menú (apartado propio, solo admin), pide dos cosas: la
dirección del nodo y su contraseña de root. El asistente hace el resto, con una comprobación visible en
cada paso:

1. Alcance en 22 y 8006.
2. Entrada por SSH y `pveversion`, para confirmar que el host es Proxmox VE.
3. La huella de la clave del host, que confirmas una vez. Se toma de la propia
   conexión y se fija en el `known_hosts` de WebKVM. Para compararla en el nodo,
   ejecuta `for f in /etc/ssh/ssh_host_*_key.pub; do ssh-keygen -lf "$f"; done`
   y usa la línea del tipo de clave que muestra el asistente.
4. La clave SSH del clúster de WebKVM se añade a los `authorized_keys` de `root`
   (solo si falta) y luego se entra con ella para probarla.
5. Se crean rol, usuario y token de API de mínimo privilegio con `pveum`
   (`VM.Audit`, `VM.Backup`, `Datastore.Audit`, `Datastore.AllocateSpace`,
   `Sys.Audit`) y se lee el inventario con ese token como última prueba. En ese
   momento también se fija el certificado de la API, así que las llamadas se
   verifican sin confiar en una CA desconocida. Si el nodo regenera su
   certificado (`pvecm updatecerts`), vuelve a conectarlo.

Lo que crea, para que puedas revisarlo o borrarlo:

| Objeto | Nombre |
|---|---|
| rol | `WebKVMMigrate` |
| usuario | `webkvm-migrate@pve` |
| token | `webkvm-migrate@pve!migrate` (sin separación de privilegios) |
| clave autorizada | la clave del clúster de WebKVM en `/root/.ssh/authorized_keys` |

**Desconectar**, en el mismo diálogo, borra el token, el usuario, el rol y la
clave autorizada, y olvida la conexión guardada. La contraseña solo se usa en
esos pasos: no se guarda y no se registra en ningún log.

La conexión se guarda en `<data-dir>/pve-connection.json` con permisos `0600`,
así que tras conectar una vez el diálogo solo pregunta qué invitado importar.

> La huella la fija el asistente, no `ssh-keyscan`. Un `ssh-keyscan` a secas
> también sondea los tipos `sk-*` (llave física), el nodo rechaza esos sondeos y
> una cárcel de fail2ban en el nodo los cuenta y puede bloquear al servidor
> WebKVM.

## Conectar un nodo a mano (avanzado)

Para quien no quiera dar la contraseña de root a WebKVM.

### 1. Un token de la API de Proxmox

```sh
pveum role add WebKVMMigrate -privs "VM.Audit VM.Backup Datastore.Audit Datastore.AllocateSpace Sys.Audit"
pveum user add webkvm-migrate@pve
pveum acl modify / --users 'webkvm-migrate@pve' --roles WebKVMMigrate --propagate 1
pveum user token add webkvm-migrate@pve migrate --privsep 0
```

El valor del token se muestra una sola vez. `Datastore.Audit` y
`Datastore.AllocateSpace` los necesita `vzdump`; si quieres restringirlos,
limítalos al almacenamiento que usa el invitado.

> Un token creado con `--privsep 1` que lleva sus propias ACL **no** se aplica:
> la API sigue respondiendo `403 Permission check failed` incluso con el rol
> concedido directamente sobre `/vms/<id>`. Usa `--privsep 0`.

### 2. Acceso SSH desde el servidor WebKVM

El host WebKVM debe llegar al nodo como `root` (o un usuario autorizado a
ejecutar `vzdump`, `vma`, `qemu-img` y escribir en `/var/tmp`). Por defecto usa
su propia clave del clúster (`<data-dir>/cluster-ssh/id_ed25519`, la que se ve
en **Nodos → acceso de clúster**); autoriza su clave pública en el nodo una vez:

```sh
echo 'ssh-ed25519 AAAA… webkvm' >> /root/.ssh/authorized_keys
```

También vale una clave dedicada: créala y pasa su ruta absoluta en el formulario
o con `--ssh-key`.

La clave del host se verifica. Añade todos los tipos que ofrezca el nodo, porque
este cliente puede negociar uno distinto del que usó OpenSSH:

```sh
ssh-keyscan -t rsa -t ecdsa -t ed25519 pve >> /root/.ssh/known_hosts
```

## Desde la web

**Migración**. La página tiene dos partes: los nodos preparados y los invitados
del nodo elegido.

**Conectar un nodo** abre un asistente de cuatro pasos. Primero eliges cómo:
con la contraseña de root (lo recomendado; WebKVM comprueba el nodo, autoriza su
clave, crea el token y no guarda la contraseña), con un token y una clave que ya
tengas, o preparando el nodo a mano, en cuyo caso la página te da los comandos
`pveum` y la clave pública del clúster para copiar. Después pides los datos,
WebKVM comprueba el nodo y te enseña la versión de Proxmox y la huella del host,
y al confirmar te muestra qué ha creado: rol, usuario, token, clave autorizada,
huella y certificado fijados. Si algo falla, el paso que falla lo dice.

En el paso de datos puedes pulsar *Buscar en la red*: escanea la red local del
servidor en el puerto 8006 y te ofrece los Proxmox que encuentre. Es un escaneo
real, solo para administradores, y un IDS de la red lo verá.

**Importar un invitado**. Marca uno o varios en la tabla, elige las opciones
comunes (pool, red, modo, conservar MAC, arrancar) y, si hace falta, una carpeta
temporal distinta de `/var/tmp`. Antes de migrar, la página comprueba para cada
invitado el espacio, las herramientas del nodo, el pool, el nombre y la red; si
alguna línea falla, no deja importar y dice cuál. La importación va de uno en
uno; si uno falla, los demás siguen y el fallido se puede reintentar. Al
terminar, un informe separa lo creado, lo que no se migró (snapshots, variables
EFI, TPM) y los fallos.

La página guarda todos los nodos conectados en una lista, cada uno con su
*Comprobar* y su *Desconectar*. También hay un botón *Migrar desde Proxmox* en
la lista de VMs vacía que abre la misma página.

## Desde el CLI

Cuando el asistente ya ha conectado un nodo, el CLI reutiliza esa conexión:

```sh
webkvm-cli pve list
webkvm-cli pve preflight --host 192.0.2.10 --vmid 118 --type qemu --name mi-vm --pool webkvm-disks --network br0
webkvm-cli pve import --vmid 118 --type qemu --name mi-vm --pool webkvm-disks --network br0
webkvm-cli pve discover
```

`pve discover` pregunta al servidor por los Proxmox de su red. `pve preflight`
hace las mismas comprobaciones que la página y termina con código 1 si alguna
falla, así que sirve para condicionar un script. `--temp-dir` cambia la carpeta
temporal del nodo (por defecto `/var/tmp`).

Con credenciales propias, añade `--host`, `--token-id` y `--token-secret` (y
`--ssh-key` si el nodo no confía en la clave del clúster).

`--type lxc` para un contenedor. `--mode stop` apaga el invitado para la copia
en vez del `snapshot` por defecto (en vivo, sin cortar el servicio).
`--keep-mac` conserva la dirección MAC original. `--insecure` también deja de
verificar el certificado TLS de Proxmox, igual que para la API de WebKVM.

## Qué se migra

- vCPU, RAM, discos con su bus (sata, scsi, virtio, ide) y su orden
- Tipo de máquina (`pc`/`q35`), firmware UEFI, modelo de vídeo, reloj RTC
- Una interfaz de red por cada una de Proxmox, todas en la red que elijas
- Canal del agente invitado, autostart, descripción y etiquetas
- Dispositivo TPM (con estado nuevo)

## Qué no se migra

- **Snapshots.** `vzdump` los excluye por diseño. El importador avisa con el
  número que tenga el origen.
- **Variables EFI.** La VM recibe unas nuevas; la configuración de arranque
  seguro no se traslada.
- **Estado del TPM.** Se crea un TPM vacío: las claves de BitLocker y los
  secretos sellados se pierden.
- **Puntos de montaje del contenedor (`mpN`)**, features y mapeo sin
  privilegios.
- **Passthrough PCI/USB, `args`, `hookscript`.**
- **Direcciones MAC** salvo que lo pidas (duplicarlas en la red de destino es
  peor que asignar nuevas).
- **Modelo de CPU**: el destino usa `host-passthrough`.

## Después de migrar un contenedor

Un contenedor que no arranca systemd (por ejemplo una plantilla Alpine) no
responde a un apagado ordenado una vez vive en Incus, así que el `stop` de
WebKVM agota el tiempo y el borrado se rechaza mientras siga en marcha. Usa la
parada forzada (`webkvm-cli vms forceoff <nombre>`, o la parada forzada en la
UI) y bórralo después.

## Espacio

El nodo necesita sitio para el archivo, los discos raw extraídos y los qcow2
convertidos a la vez: aproximadamente el doble de la suma de los discos del
invitado. La migración comprueba el espacio libre en `/var/tmp` antes de
empezar y se niega indicando cuánto necesita. Si la raíz del nodo es pequeña,
indica otra carpeta con `--temp-dir` o en el campo de la página: la comprobación
se hace sobre esa ruta. El directorio temporal se borra al terminar bien y al
fallar, incluso si la petición se cancela.
