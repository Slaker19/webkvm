# Runbook del clúster HA

Guía del operador para la función opcional Cluster/HA de WebKVM: instalar el
stack, crear el clúster, fencing, acceso SSH gestionado a otros nodos, abrir y
editar VMs desde cualquier nodo, y HA por carga (KVM e Incus).

Etiquetas de evidencia usadas en este documento:

- **medido** — observado en un entorno de pruebas privado; no es una cifra de capacidad de producción.
- **solo simulado** — cubierto por tests unitarios, mocks o una copia temporal
  del CIB.
- **no probado en vivo** — implementado y revisado, nunca ejecutado en un nodo
  real.

Guía complementaria: [GUIDED-VALIDATION.es.md](GUIDED-VALIDATION.es.md)
(checklist paso a paso de la UI para el operador). Versión en inglés:
[HA-CLUSTER.md](HA-CLUSTER.md).

## Contenido

1. [Elige tu camino](#1-elige-tu-camino)
2. [Distribuciones soportadas](#2-distribuciones-soportadas)
3. [Instalar las dependencias](#3-instalar-las-dependencias)
4. [Crear el clúster desde el panel](#4-crear-el-clúster-desde-el-panel)
5. [Fencing](#5-fencing)
6. [Acceso SSH gestionado a nodos KVM remotos](#6-acceso-ssh-gestionado-a-nodos-kvm-remotos)
7. [Abrir y editar VMs e Incus desde cualquier nodo](#7-abrir-y-editar-vms-e-incus-desde-cualquier-nodo)
8. [HA por carga (KVM e Incus)](#8-ha-por-carga-kvm-e-incus)
9. [Resultados de validación](#9-resultados-de-validación)
10. [Límites conocidos y qué no está validado en vivo](#10-límites-conocidos-y-qué-no-está-validado-en-vivo)
11. [Resolución de problemas](#11-resolución-de-problemas)
12. [Topología de referencia y operación diaria](#12-topología-de-referencia-y-operación-diaria)

## 1. Elige tu camino

| | FÁCIL (asistente de la UI) | AVANZADO (comandos manuales) |
|---|---|---|
| Dependencias | Página Nodos, tarjeta "Dependencias de Cluster y HA", botón "Instalar dependencias de cluster/HA" | `webkvm-cli ha deps ...` o `webkvm-ha-stack` |
| Clúster | Página Nodos, asistente "Crear el clúster" (modo Fácil) | `pcs host auth`, `pcs cluster setup`, `pcs stonith sbd enable` a mano |
| SSH a otros nodos | Tarjeta "Acceso del clúster (SSH gestionado)" | `ssh-keygen` / `authorized_keys` a mano y registrar el nodo |
| HA por carga | Interruptor "Alta disponibilidad" en una VM o contenedor, panel "Cargas HA" | `pcs` sobre el CIB (ver sección 12) |

La tarjeta y el asistente tienen también modo Avanzado (lista de paquetes,
capas opcionales, clústeres de dos nodos, fencing adicional). Elige un camino
por clúster; no mezcles recursos creados por la UI (`ha-kvm-*`, `ha-incus-*`)
con otros escritos a mano para la misma carga.

Qué necesita cada nodo antes de empezar:

1. La misma distribución y versión en todos los nodos (sección 2).
2. WebKVM instalado en todos, con `modules.cluster_ha` apagado hasta instalar
   los paquetes.
3. Un hostname resoluble y una red privada de clúster entre los nodos.
4. Un dispositivo watchdog (`ls /dev/watchdog*`): hardware, `i6300esb` en una
   VM, o `softdog` solo para pruebas (sección 5).
5. Para cargas Incus: un clúster Incus con un pool `linstor` o `ceph`.
6. Para nodos KVM remotos: una cuenta SSH en cada nodo con acceso a libvirt.
7. Root o `sudo` en cada nodo. Ni el asistente ni el instalador piden nunca la
   contraseña de `hacluster`.

## 2. Distribuciones soportadas

| Distribución | Nivel | Qué hace WebKVM |
|---|---|---|
| Ubuntu 22.04 o superior | Soportada | Instalación automática desde los repositorios de la distro |
| Debian 12 o superior | Soportada | Instalación automática desde los repositorios de la distro |
| Derivadas de Debian/Ubuntu | Experimental | Igual, pero debes aceptar el nivel experimental |
| Fedora | Experimental | `dnf install` tras tu confirmación. Fedora 44 usa DNF5: las llamadas del instalador se revisaron para DNF5 pero **no se ejecutaron en una Fedora real** (no probado en vivo) |
| Derivadas de RHEL (RHEL, Rocky, Alma, CentOS, Oracle) | Experimental | Igual que Fedora, pero debes habilitar a mano el repositorio High Availability (WebKVM nunca habilita repositorios) |
| Arch, Manjaro y derivadas | Guiada | Ningún paquete del stack está en core/extra (comprobado con `pacman -Si` en una VM Arch real): todo viene de AUR y lo instalas tú como usuario normal |

Reglas que valen en todas:

- Nunca mezcles distribuciones en un clúster: una distro y una versión de Incus
  por clúster. La tabla de miembros avisa de distribuciones, versiones de
  distribución y versiones de Incus distintas.
- DRBD 9 / LINSTOR: solo en apt (Ubuntu/Debian, desde LINBIT) o guiado. El
  repositorio de LINBIT debe estar ya configurado por ti; WebKVM nunca añade
  repositorios de terceros ni canaliza un script a una shell. En
  Fedora/derivadas de RHEL LINSTOR es manual. En Arch `drbd-dkms` es un
  paquete AUR y LINSTOR no está empaquetado.
- Arch: WebKVM nunca ejecuta ayudantes AUR ni `makepkg`, nunca compila como
  root y nunca ejecuta un `pacman -Sy` suelto. Si faltan las bases de datos de
  paquetes te pide que ejecutes tú `sudo pacman -Syu`.
- Derivadas de RHEL: se muestra el comando del repositorio, por ejemplo
  `sudo dnf config-manager --set-enabled highavailability` (requiere
  `dnf-plugins-core`; el id puede variar según la versión:
  `dnf repolist --all`). RHEL usa `subscription-manager repos --enable` y
  necesita una suscripción con High Availability.

Verificado en nodos reales: Ubuntu 26.04 (`ha deps check` informó
`apt`/`supported`, watchdog `i6300esb`) y Arch (`ha deps check` informó
`pacman`/`partial`, seis paquetes AUR; no se instaló nada). Debian 13 no se
verificó en vivo.

## 3. Instalar las dependencias

La instalación base de WebKVM no incluye clustering. Instala el stack en
**todos** los miembros, un nodo cada vez. `webkvm-ha-stack` es una de tres
entradas equivalentes, no el único instalador.

### 3.1 Desde la UI

1. Abre la página Nodos, tarjeta "Dependencias de Cluster y HA".
2. Modo Fácil: pulsa "Instalar dependencias de cluster/HA", lee el plan y
   confirma. Modo Avanzado: elige las capas opcionales (DRBD/LINSTOR, agentes
   de fencing de energía), revisa cada paquete y copia los comandos exactos.
3. En Fedora/derivadas de RHEL marca el reconocimiento de nivel experimental.
   En Arch no hay botón de instalar: ejecuta los comandos mostrados y pulsa
   "Verificar de nuevo".
4. Repite en cada nodo (el bloque "Instalar en cada nodo" enlaza a la web de
   cada uno) y pulsa "Activar módulo" en cada uno.

### 3.2 Desde la CLI

```bash
webkvm-cli ha deps check                         # solo lectura, sin root
sudo webkvm-cli ha deps install                  # muestra el plan y pide confirmar
sudo webkvm-cli ha deps install --yes            # sin terminal: --yes es obligatorio
sudo webkvm-cli ha deps install --storage        # añade DRBD/LINSTOR donde estén empaquetados
sudo webkvm-cli ha deps install --accept-experimental --yes   # Fedora, derivadas de RHEL, Arch
webkvm-cli ha deps check --json                  # para automatización
```

Códigos de salida (compartidos con `webkvm-ha-stack`):

| Código | Significado |
|---|---|
| 0 | OK |
| 1 | `check` encontró componentes que faltan |
| 2 | Uso o privilegios (por ejemplo `install` sin root o sin `--yes`) |
| 10 | Distribución, nivel o repositorio no instalable tal cual (no soportada, experimental no aceptada, falta el repositorio HA, faltan las bases de datos de pacman) |
| 11 | Fallo del gestor de paquetes o del preflight (la limpieza de unidades ya se ejecutó) |
| 12 | Hay unidades del clúster en marcha que requieren tu acción |
| 13 | La parte de WebKVM está hecha; quedan pasos manuales (por ejemplo los paquetes AUR) |

### 3.3 Con el script `webkvm-ha-stack`

```bash
sudo webkvm-ha-stack --check       # lo instala el instalador de WebKVM; solo lectura
sudo webkvm-ha-stack --install --yes
sudo webkvm-ha-stack --doctor      # servicios, DRBD, quórum, puertos, watchdog, errores del kernel
webkvm-ha-stack --json --check
```

Desde un checkout o el tarball de release usa `scripts/install-ha-stack.sh`
con los mismos flags. Opciones extra: `--accept-experimental`, `--with-incus`
y `--with-drbd-dkms` (solo apt), `--load-drbd`. Incus y DKMS ya no se instalan
por defecto.

### 3.4 Qué hace y qué nunca hace el instalador

La instalación es fail-closed y no enmascara unidades de systemd:

1. Instantánea: registra si `corosync`, `pacemaker`, `pcsd` y `sbd` (y las
   unidades de LINSTOR con `--storage`) están habilitadas/activas.
2. Instalación: instala los paquetes; un fallo es un error, nunca se ignora.
3. Restauración: en cualquier salida deshabilita y detiene SOLO las unidades
   que estaban definitivamente deshabilitadas e inactivas antes. Las que
   estaban habilitadas o activas, o cuyo estado no se pudo leer, no se tocan.
4. Verificación: vuelve a leer el estado de las unidades.

Si una unidad que no estaba en marcha sigue en marcha, el resultado la lista
en `units_active` con el comando exacto para detenerla. Las unidades cuyo
estado previo no se pudo leer van en `unknown_units` y se dejan como están:
revísalas tú con `systemctl status`.

Nunca forma un clúster, formatea discos, escribe configuración de SBD/fencing
ni arranca Pacemaker. Estado: la lógica del instalador se ejercita en tests
con un ejecutor de comandos simulado; **no se ejecutó de verdad en un nodo
vivo** durante la validación (no probado en vivo). Ruta de instalación en
Arch: solo se ejecutó `check` en una VM real.

## 4. Crear el clúster desde el panel

Estado: el asistente **se probó en vivo el 2026-12-11** en dos clústeres de tres
nodos: Debian 13 (contra la 0.1.20) y Ubuntu 26.04.1 con el binario de la
siguiente versión. La formación por la API (`/api/modules/ha/cluster/{auth,plan,setup}`)
llegó a `3/3` nodos con quórum y `stonith enabled` en ambos. En 0.1.20 la
formación en Debian 13 aún exige dos pasos manuales que la vista previa no
puede hacer por ti: apartar el `corosync.conf` de fábrica y autenticar cada nodo
consigo mismo (`pcs host auth <nodo>`); están corregidos en el árbol de la
próxima versión. Revisa el plan antes de confirmar.

### 4.0 Nodos nuevos en Debian 13 y Ubuntu 26.04

Ambas distribuciones instalan un `corosync.conf` de fábrica con `cluster_name` y
sin nodelist real. En 0.1.20 eso hace que el estado del clúster lea `degraded` y
que `pcsd` no guarde `known-hosts`, así que hay que:

```bash
sudo mv /etc/corosync/corosync.conf /etc/corosync/corosync.conf.dist
printf '<contraseña de hacluster>\n' | sudo pcs host auth "$(hostname)" -u hacluster
```

en **cada** nodo antes de abrir el asistente. Desde la 0.1.21 el paso 2 de
autenticación aparta el placeholder por ti (deja una copia `.webkvm-backup`) y
crea la entrada local de `known-hosts`, así que en nodos nuevos no hace falta
nada de lo anterior. Desde la 0.1.24 se aparta también el CIB vacío que deja el
primer arranque del paquete de Pacemaker en `/var/lib/pacemaker/cib` (como
`cib.xml.webkvm-backup`); antes detenía el plan con `cluster_exists`. Un CIB con
nodos o recursos no se toca nunca. Si el plan se bloquea con
`self_resolution` porque cloud-init dejó el hostname en `127.0.1.1`, el paso
«Revisar el plan» muestra un botón **Corregir el hostname de este nodo** (o, por
API):

```bash
curl -k -X POST https://NODO:8080/api/modules/ha/cluster/hosts-fix -b cookie -H 'X-CSRF-Token: …'
# devuelve backup_dir; para deshacer:
curl -k -X POST https://NODO:8080/api/modules/ha/cluster/hosts-fix/revert -d '{"backup_dir":"…"}'
```

Los nodos del clúster quedan además exentos del jail SSH al formarse el clúster:
unos intentos SSH fallidos entre nodos ya no cortan corosync ni tumban el quórum.

### 4.1 El asistente de 4 pasos

1. **Nodos y red**: cada miembro con la IP que usan los demás. El nodo local y
   los nodos registrados vienen rellenados. Se recomiendan tres nodos; dos solo
   se permiten explícitamente en modo Avanzado.
2. **Fencing y SBD**: tipo de watchdog y timeout de SBD (5 a 120 s).
3. **Revisar el plan**: bloqueos, avisos y los comandos exactos.
4. **Crear el clúster**: confirma marcando la casilla y escribiendo el nombre
   del clúster.

Comandos que ejecuta el asistente (se muestran en el paso 3, como líneas
`sudo`):

```bash
sudo pcs cluster setup CLUSTER node1 addr=IP1 node2 addr=IP2 node3 addr=IP3
sudo pcs stonith sbd enable watchdog=/dev/watchdog SBD_WATCHDOG_TIMEOUT=5
sudo pcs cluster start --all
sudo pcs cluster enable --all            # solo con "Iniciar los servicios del clúster en el arranque"
sudo pcs property set stonith-enabled=true stonith-watchdog-timeout=10s no-quorum-policy=stop
```

El dispositivo watchdog y el timeout salen de tus elecciones (el timeout de
arriba es un ejemplo). El fichero de SBD lo editas tú en cada nodo
(`/etc/default/sbd` o `/etc/sysconfig/sbd`: `SBD_WATCHDOG_DEV`,
`SBD_WATCHDOG_TIMEOUT`, `SBD_PACEMAKER=yes`).

### 4.2 Por qué `pcs host auth` y la contraseña de hacluster son manuales

Una contraseña en la línea de comandos aparece en la lista de procesos. El
asistente nunca la pide: te muestra los pasos y después comprueba el fichero de
known-hosts de `pcsd` (bloqueo `host_auth_missing` hasta que esté hecho). En
cada nodo:

```bash
sudo passwd hacluster                         # la misma contraseña fuerte en todos
sudo systemctl enable --now pcsd
```

Después, en un nodo (pcs pide la contraseña de forma interactiva):

```bash
sudo pcs host auth node1 node2 node3 -u hacluster
```

### 4.3 Tipos de watchdog

| Tipo | Significado |
|---|---|
| hardware | El mejor: un temporizador de hardware reinicia la máquina aunque el kernel esté congelado |
| `i6300esb` | Bueno dentro de una VM: el hipervisor emula el watchdog y reinicia la VM |
| `softdog` | Último recurso, solo pruebas: vive en el kernel y no protege ante un kernel colgado (el asistente muestra un aviso) |
| ninguno | SBD no se puede configurar: carga un módulo o añade un watchdog virtual |

VM de Proxmox: Hardware, Añadir, Watchdog, modelo `i6300esb`, acción `reset` y
reinicia la VM.

### 4.4 Seguridad

- Un clúster que ya existe en el nodo nunca se toca: el asistente se detiene
  con "Ya existe un clúster en este nodo". Elimínalo a mano antes si de verdad
  quieres empezar de cero.
- No se cambia nada hasta el último paso; una creación interrumpida lista los
  comandos que faltan.
- Tras crearlo, ejecuta "Comprobar la preparación HA" y después la prueba de
  fencing (sección 5).

## 5. Fencing

El fencing aquí es **SBD en modo solo watchdog** (`stonith-watchdog-timeout`,
sin dispositivos stonith): un nodo que pierde el clúster se reinicia a sí mismo
con su watchdog. El failover automático y el HA por carga se rechazan hasta que
el fencing esté demostrado.

### 5.1 Resultado medido

Colgar un nodo (kernel panic por sysrq, ver abajo) en el entorno de pruebas: la
pérdida se detectó y el fencing terminó en unos 20 s (igual a
`stonith-watchdog-timeout=20s`), la VM la reinició su watchdog `i6300esb` y
volvió sola, y el clúster mantuvo el quórum (2/3) todo el tiempo. Después
Pacemaker registró un `fence_event ... status="success"` en `pcs status xml`,
que es lo que el producto interpreta como "fencing demostrado". Una segunda
prueba midió ~18 s. Ambas: **medido** en el entorno de pruebas.

### 5.2 Pruébalo con honestidad: simula un fallo

Con fencing solo watchdog, `pcs stonith fence NODO` sobre un nodo **sano** no
garantiza que se reinicie: sin dispositivo de fencing, Pacemaker solo da por
hecho que el nodo se aisló a sí mismo tras el timeout. No demuestra nada. La
prueba fiable es colgar el objetivo de verdad. En el nodo que quieres aislar,
como root:

```bash
echo 1 > /proc/sys/kernel/sysrq
echo c > /proc/sysrq-trigger          # kernel panic: el watchdog reinicia el nodo
```

Reglas: usa un nodo que no ejecute el plano de control de WebKVM, hazlo en una
ventana de mantenimiento, y espera que el nodo desaparezca 20 a 30 s y vuelva
solo.

En la UI (página Nodos, "Probar el fencing"): el panel detecta cómo aísla el
clúster. Con un dispositivo de fencing ofrece la prueba directa ("Aislar este
nodo ahora", con confirmación escrita). Con solo watchdog ofrece "Simular un
fallo": elige el nodo, copia el comando (`sudo sh -c 'echo 1 >
/proc/sys/kernel/sysrq; echo c > /proc/sysrq-trigger'`), ejecútalo tú en ese
nodo y pulsa "Ya lo he ejecutado: esperar la evidencia". WebKVM no cuelga nada.
La página consulta cada 5 s durante un máximo de 10 minutos. La prueba directa
sobre un nodo sano se rechaza con `watchdog_only_unreliable`. Flujo de la UI:
**no probado en vivo** (el cuelgue en sí se hizo a mano y se midió).

Evidencia de solo lectura desde cualquier nodo o la API:

```bash
pcs stonith history show NODO
pcs status xml | grep fence_event
curl -k -H "Authorization: Bearer $TOKEN" https://VIP:8080/api/ha/fencing/evidence
```

`GET /api/ha/fencing/evidence` devuelve el modo (`watchdog_only`, `device` o
`none`), si está demostrado, los eventos y la plantilla del comando de cuelgue.

**La evidencia persiste tras reiniciar el clúster.** Pacemaker guarda
`fence_history` solo en memoria: tras un reinicio completo del clúster (hallado
en el entorno de pruebas, donde las dos pruebas reales y deliberadas de fencing del día
anterior desaparecieron de `pcs stonith history` y solo quedó el fence del
arranque en frío) el fencing volvería en silencio a "sin probar". Por eso WebKVM
vuelca cada evento `reboot`/`off` exitoso que lee de un nodo de este clúster en
un libro de evidencia, `DATA_DIR/ha-fencing-events.json` (0600, máximo 50
eventos, el más reciente primero, se reinicia si cambia el nombre del clúster).
El libro también se rellena en segundo plano cada 60 s (primera pasada ~10 s tras arrancar, con espera creciente hasta 5 min si falla la sonda) mientras el módulo HA esté activo, así que un evento se captura aunque nadie abra la página de readiness. La evidencia es historial más libro; cada evento lleva `source` (`history` o
`ledger`) y `recorded_by` puede ser `ledger`. La API de fencing directo nunca
alimenta el libro en modo `watchdog_only`, y un fichero corrupto o que no sea
0600 se ignora.

### 5.3 Watchdog de una VM Proxmox

Para nodos de prueba que son VMs Proxmox, el watchdog es un dispositivo de
la VM: `model=i6300esb,action=reset` (Hardware, Añadir, Watchdog). Con una
`action` distinta de `reset` la VM no se reinicia cuando salta el watchdog.

### 5.4 Segunda capa

SBD con watchdog de VM funciona; se recomienda además fencing por hipervisor
(`fence_pve`) o por BMC (Redfish/IPMI). El instalador solo instala los agentes;
la configuración es un paso posterior. Una instalación de prueba en un solo host
no protege de perder ese host.

## 6. Acceso SSH gestionado a nodos KVM remotos

WebKVM abre y edita VMs de otros nodos KVM por libvirt sobre SSH con **una
clave propia**. WebKVM nunca copia la clave a un nodo: ejecutas un comando por
nodo. Estado: probado con mocks en tests unitarios; el cliente libvirt del
entorno de pruebas (12.0.0) enlaza libssh y sshd permite el reenvío (comprobaciones de
solo lectura). El flujo completo en la UI **no está probado en vivo**.

### 6.1 Configurarlo (página Nodos, tarjeta "Acceso del clúster (SSH gestionado)")

1. **Clave del clúster**: "Generar clave del clúster" crea un par ed25519 en
   `DATA_DIR/cluster-ssh/`. La clave privada nunca sale de este servidor.
2. **Autorizar**: para cada nodo remoto, copia el comando y ejecútalo en ese
   nodo con el usuario SSH del nodo. Instala esta línea de `authorized_keys`:

   ```text
   restrict,port-forwarding,permitopen="127.0.0.1:*" ssh-ed25519 AAAA... comentario
   ```

   `restrict` desactiva todo salvo lo listado; la clave solo puede reenviar a
   `127.0.0.1` de ese nodo (necesario para el túnel de la consola).
3. **Verificar la identidad**: "Comprobar huella del host" lee la clave de host
   SSH del nodo. Compara la huella SHA-256 en el nodo y luego fíjala:

   ```bash
   ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub
   ```

4. **Probar**: "Probar conexión" recorre clave, huella del host, login SSH y
   libvirt, e informa del primer fallo con un código estable (sección 11).

Registra antes el nodo con una dirección simple
`qemu+ssh://[usuario@]host[:puerto]/system` (sin contraseña ni query;
`qemu+tcp` se rechaza).

### 6.2 Rotación de la clave (probar antes de confirmar)

1. "Iniciar rotación" crea una clave pendiente. La actual sigue funcionando.
2. Autoriza la clave NUEVA en todos los nodos (la tarjeta muestra el comando
   por nodo).
3. "Probar todos los nodos" entra en cada nodo habilitado con la clave
   pendiente. El resultado vale 15 minutos.
4. "Cambiar a la clave nueva" se rechaza (`rotation_unverified`) salvo que todos
   los nodos libvirt habilitados hayan aceptado la clave nueva; se puede forzar
   con una confirmación explícita, y entonces los nodos que no la aceptaron
   responden `ssh_auth_denied`.
5. "Volver a la clave anterior" restaura la clave activa antes del último
   cambio (solo se conserva una clave anterior).

"Cancelar rotación" descarta la clave pendiente.

### 6.3 Ajustes y ficheros relacionados

- `cluster.libvirt_transport`: `libssh2` (por defecto, el cliente libssh2
  integrado de libvirt con el `known_hosts` fijado propio de WebKVM, falla
  cerrado si no coincide), `libssh` (cliente libssh de libvirt, mismas
  comprobaciones) o `ssh` (el binario `ssh` del sistema). Medido en vivo:
  `libssh` se detiene exactamente 5 s (o se cuelga) en cada respuesta de más de
  ~4 KB (listas de VM y snapshots, `ssh/test`); `libssh2` y `ssh` responden en
  menos de 5 ms. Usa `libssh` o `ssh` si la prueba informa
  `transport_unsupported`. Límite conocido: libssh2 solo verifica una huella
  ECDSA fijada (la que WebKVM fija si el nodo la ofrece); un nodo con solo
  clave de host ed25519 falla cerrado como `host_key_changed`: usa `libssh`.
  Se aplica a conexiones nuevas. Las llamadas a un nodo de más de 3 s se
  registran como `libvirt_remote_slow`.
- `DATA_DIR/cluster-ssh/` (clave privada, huellas fijadas) está **excluido de
  las copias de configuración** (cubierto por un test). Al restaurar una copia
  en un servidor nuevo debes generar y autorizar una clave otra vez.
- La clave gestionada abre todos los nodos: mantén mínimo el usuario SSH
  dedicado y rota la clave si sospechas una fuga.

### 6.4 `ui_url` por nodo y por qué las direcciones privadas fallan desde tu PC

La dirección del nodo que usa WebKVM suele estar en la red privada del clúster
(por ejemplo `198.51.100.x`), que tu PC no alcanza. En cada nodo rellena
"Dirección en tu red (URL)" (`ui_url`), la dirección por la que TÚ llegas a ese
nodo, por ejemplo `https://192.0.2.10:8080`. Solo se admite
`esquema://host:puerto` (sin ruta, credenciales ni query). Se usa para enlaces y
el botón "Abrir WebKVM", y se devuelve junto a los errores `remote_unsupported`
para que la UI ofrezca abrir el nodo. Abre el propio panel por la VIP de la LAN,
no por la red privada.

## 7. Abrir y editar VMs e Incus desde cualquier nodo

El acceso remoto es **solo para administradores**. Usa `?node=` (y
`hv=kvm|incus` cuando el nombre del miembro Incus coincide con un hostname
KVM). Estado de validación (lab v0.1.12, tres Ubuntu VMs bajo Proxmox): la
edición remota, la consola noVNC y el SSH gestionado (rotación/test/rollback
de claves) se ejercitaron **en vivo** con un navegador real; SPICE y la
consola serie remota siguen **sin probar en vivo**.

Qué funciona en remoto, por clase de ruta (79 rutas: 37 A, 16 B, 26 L):

| Clase | Significado | Ejemplos |
|---|---|---|
| A | Se sirve igual | Detalle de VM, acciones de energía, lista de discos, `/meta`, `/boot`, `/autostart`, `/snapshots`, agente invitado, serie |
| B | Se sirve con adaptación | Migrar (orquestada por el cliente), adjuntar disco, redes, `/cover`, `/cloudinit`, `/logs`, consola (`/vnc*`, `/spice*`, `/graphics`, `/console-ticket`), `GET /api/vms` (federado, con `node_id` y `stale`) |
| L | Solo local: responde `501 remote_unsupported` | clonar, clonar en lote, mover almacenamiento, exportar, backup, firewall, alertas, planificador, `/metrics*`, `/disks/{dev}/probe`, `/vlan-support` |

Para la clase L abre ese nodo en su propio WebKVM (`ui_url`).

Consola remota: VNC y serie van por un túnel SSH `direct-tcpip` a
`127.0.0.1:<puerto>` de ese nodo, con la huella fijada; los tickets están
ligados a (nodo, VM). SPICE en el navegador no está disponible en remoto: usa
noVNC o descarga el fichero `.vv` (SPICE remoto: no probado en vivo).

Errores posibles (el cuerpo trae `code`, `node`, `node_id`; nunca la salida
cruda de ssh):

| Código | HTTP | Significado | Solución |
|---|---|---|---|
| `node_unreachable` | 502 | No se alcanza el puerto SSH del nodo | Revisa alimentación, host, puerto, firewall |
| `node_timeout` | 504 | El nodo no respondió a tiempo | Revisa la red y la carga; reintenta |
| `ssh_auth_denied` | 502 | El nodo rechazó la clave del clúster | Ejecuta el comando de autorización en el nodo y prueba de nuevo |
| `host_key_unpinned` | 409 | Huella del host sin confirmar | "Comprobar huella del host", compara y fija |
| `host_key_changed` | 409 | La huella difiere de la fijada | ¿Reinstalado? revisa y reemplaza; si no, trátalo como un incidente |
| `node_disabled` | 404 | El nodo está desactivado | Actívalo en Nodos |
| `transport_unsupported` | 501 | El cliente libvirt no tiene el transporte configurado | Pon `cluster.libvirt_transport` a `libssh`, `libssh2` o `ssh` |
| `libvirt_unavailable` | 502 | SSH funciona, libvirt no responde | Arranca `libvirtd`/`virtqemud`; instala `virt-ssh-helper` o `nc` |
| `no_key` | 409 | No hay clave del clúster | Genérala |
| `remote_unsupported` | 501 | Acción solo local | Abre el WebKVM propio del nodo (`ui_url`) |
| `console_busy` | 429 | Demasiadas consolas abiertas en ese nodo | Cierra una y reintenta |
| `console_forward_denied` | 502 | El nodo rechazó el túnel | Revisa las opciones de `authorized_keys` en el nodo |
| `vm_not_running` | 409 | No hay puerto gráfico | Arranca la VM |
| `ticket_scope` | 403 | El ticket de consola es de otro nodo o VM | Cierra y vuelve a abrir la consola |

Quien no es administrador recibe 403 en cualquier `?node=` remoto. Los miembros
Incus del clúster local se alcanzan por el socket local; mover instancias entre
miembros (`POST /api/vms/{id}/move`) responde `member_offline`, `needs_stop`,
`same_member` o `not_clustered` (409) según el caso.

## 8. HA por carga (KVM e Incus)

Pacemaker es el único cerebro: el CIB es la fuente de verdad. Lo que no aparece
en "Cargas HA" nunca se toca. Todos los endpoints son solo admin y necesitan el
módulo activo. Estado de validación: el flujo de HA por carga se validó
**en vivo** en el cluster del lab v0.1.12 (tres Ubuntu VMs, Pacemaker con
quorum) vía la API del producto — readiness, evidencia de fencing, adopción,
enable, move, recuperación de failcount, mantenimiento y guards pasaron 10/10
. El 2026-12-25 se validó con una **VM KVM real** sobre DRBD (Debian 13, por la
API): activar, tirar el nodo, mover, pausar, detener y restaurar. Siguen **sin
probar en vivo** las operaciones en bloque y `cib-push --config`.

### 8.1 Activar y desactivar en la UI

1. Activa el interruptor "Alta disponibilidad" en la VM o contenedor (o usa el
   panel "Cargas HA").
2. El panel comprueba la elegibilidad. Si está bloqueada, "¿Por qué?" lista cada
   motivo con "Cómo solucionarlo" (y comandos copiables para redes de Incus).
3. El modo Fácil activa con valores por defecto. Avanzado: "Opciones de
   ubicación" (nodos permitidos, nodo preferido, stickiness, umbral de
   migración) y "Ver comandos pcs" (simulacro).
4. Confirma "Activar HA".

Requisitos del clúster (bloqueos, HTTP 409 `precondition_failed`):
`fencing_test_required`, `sbd_not_active`, `quorum_missing`,
`not_enough_nodes`, `incus_healing_enabled`, `incus_member_not_online`,
`control_plane_unhealthy`, `drbd_not_uptodate`, `not_eligible`.

Motivos de elegibilidad y soluciones:

| Motivo | Solución |
|---|---|
| `disk_not_on_replicated_storage` | Mueve los discos a un pool replicado/compartido (DRBD, LINSTOR, Ceph) |
| `xml_not_on_replicated_storage` | Mantén la definición de la VM en el sistema de ficheros replicado del clúster |
| `cd_not_on_replicated_storage` | Expulsa el CD (por ejemplo, el de cloud-init): su ISO solo existe en un nodo |
| `drbd_not_uptodate` | Espera a que termine la resincronización o arregla el nodo degradado |
| `pool_not_shared` | Usa un pool que vean todos los nodos (Incus: driver `linstor`, `ceph` o `cephfs`) |
| `local_devices` | Desconecta dispositivos USB/PCI/discos locales |
| `boot_autostart_enabled` | Desactiva el autoarranque (en Incus la propia activación pone `boot.autostart=false`) |
| `vm_running` | Apaga antes la VM KVM (v1); Pacemaker la arranca |
| `bridge_missing_on_nodes` | Crea el mismo bridge en los nodos que faltan |
| `nic_network_not_on_all_members` | Usa una red que exista en todos los miembros Incus (8.3) |
| `name_collision` | Renombra una de las cargas |
| `incus_member_not_online` | Pon el miembro Incus en línea |

El HA de KVM es para VMs sobre el volumen DRBD de este nodo; activarlo para una
VM de un nodo remoto se rechaza. Otras acciones por carga: "Mover", "Limpiar
fallos", "Mantenimiento", "Desactivar HA".

Modos de desactivación: **Pausar HA** (por defecto y el más seguro: conserva
los recursos, Pacemaker deja de actuar, la VM sigue definida y visible),
**Detenerla** (Pacemaker la para y quita los recursos), **Olvidarla** (quita
los recursos de una carga que ya está detenida; se rechaza con
`workload_active` mientras alguna parte esté en marcha, o con `workload_paused`
si está en pausa: reanúdala y luego detenla, o detenla directamente; se escribe
la clave para confirmar; no disponible en bloque). Activar/desactivar en bloque:
hasta 50 cargas, cada una se comprueba por separado.

#### Desactivar HA en una VM KVM (Detenerla / Olvidarla): qué esperar

En KVM, Detenerla y Olvidarla liberan el almacenamiento compartido de la VM. La
VM se para, su recurso DRBD baja en todos los nodos, el sistema de ficheros se
desmonta y el enlace `/etc/libvirt/qemu/<nombre>.xml` hacia el sistema de
ficheros compartido desaparece (el VirtualDomain de Pacemaker ejecutaba la VM
como dominio transitorio), así que libvirt deja de tener la VM. Si solo quieres
suspender los reinicios automáticos, usa **Pausar HA**.

**Antes de tocar el clúster**, WebKVM guarda una entrada de inventario
"liberada" en `DATA_DIR/ha-released-vms.json` (modo 0600, escritura atómica,
nunca se borra sola): nombre, UUID, XML del dominio, recurso DRBD, dispositivo,
punto de montaje, tipo de sistema de ficheros, último nodo y ubicación. El XML
sale, por este orden, de: la definición en el sistema de ficheros replicado
(solo si la VM corre en el nodo que sirve el panel), el libvirt de este nodo,
el libvirt del miembro que la ejecuta (nodo registrado) o una captura anterior.
Si no se puede capturar un XML válido con el mismo nombre (por ejemplo, la carga
está en pausa: no corre nada y el sistema de ficheros no está montado), la
desactivación se **rechaza** con `409 release_capture_failed` y no cambia nada;
reanuda la carga y repite, o pasa `accept_unrestorable=true` (en la UI, una
casilla explícita) para liberarla sin entrada restaurable. Si después la
desactivación falla sin cambiar nada, se revierte la entrada escrita por esa
petición.

La VM aparece entonces en **VMs liberadas** (panel de cargas HA y lista de VMs,
solo administradores) con la etiqueta "Liberada · almacenamiento libre" y dos
acciones:

- **Restaurar** (escribe el nombre de la VM; opcional "arrancar después"). En
  el nodo que sirve el panel, y solo tras comprobar que Pacemaker ya no
  gestiona la VM ni su recurso DRBD. Pasos:
  1. **Requisito — levantar las otras réplicas.** Tras Detener/Olvidar, el
     agente de recursos DRBD deja el recurso `down` en **todos** los nodos; con
     `quorum=majority` no se puede promover en un nodo solo. En cada uno de
     los otros nodos con réplica ejecuta `drbdadm up <res>` (la entrada los
     lista como `drbd_peers`, anotados en solo lectura al desactivar HA).
     WebKVM no puede hacerlo: no tiene canal de órdenes hacia otros nodos.
  2. `drbdadm up` aquí (si está caído) y espera a los pares. Si DRBD indica
     `quorum:no` (o, sin ese campo, no hay mayoría de réplicas conectadas) la
     restauración se detiene **antes de promover** con
     `409 drbd_peers_down`, con cada par, su estado de conexión y la orden
     exacta (`drbdadm up <res>`); el diálogo los muestra con un botón de
     copiar y un botón **Volver a comprobar** que reintenta. No queda nada
     hecho (un `up` local de esa llamada se deshace; un recurso que ya estaba
     activo sigue activo).
  3. Rechaza si otro nodo es Primary (`drbd_primary_elsewhere`) o el disco
     local no está UpToDate; `drbdadm primary`.
  4. `mkdir -p` + `mount` del dispositivo registrado **en el espacio de
     nombres de montaje del host** (`systemd-run --pipe --wait --collect`,
     como las actualizaciones del host: `webkvm.service` tiene su propio
     espacio de montaje por `ProtectSystem=full`/`PrivateTmp`, y un montaje
     hecho ahí es invisible para libvirt y Pacemaker y deja DRBD abierto).
     Después `findmnt` en el espacio del host debe mostrarlo; si no, se
     deshace todo (`mount_not_visible`).
  5. `virsh define` del XML guardado (o de la definición del sistema de
     ficheros si tiene el mismo nombre y UUID; la respuesta indica
     `xml_differs`).
  6. Solo tras un `define` correcto: la definición se guarda en el sistema de
     ficheros replicado (`<ruta config>` o `<mnt>/<nombre>.xml`: escritura
     atómica, 0600, solo si no existe ningún fichero ahí — nunca se
     sobrescribe un fichero que no sea la definición de esta VM,
     `xml_link_failed`) y `/etc/libvirt/qemu/<nombre>.xml` pasa a ser un
     enlace a ella (`ln -sfnT`, espacio del host), que es lo que esperan la
     activación de HA (`xml_not_on_replicated_storage`) y `config=` de
     VirtualDomain. La respuesta indica `xml_linked`.
  7. `virsh start` opcional.

  Cualquier fallo deshace lo que hizo esa llamada, en orden inverso
  (`undefine --keep-nvram`, borrar el fichero de definición que escribió,
  `umount` en el espacio del host, `drbdadm secondary`, `drbdadm down`);
  nunca se borran datos. Una VM ya definida con el UUID guardado solo es
  no-op (`changed:false`) si el montaje es visible para el host, DRBD es
  Primary aquí y la definición está enlazada; si no, se reparan las piezas
  que faltan (montaje, promoción, enlace — el dominio existente nunca se
  borra). Otro dominio con el mismo nombre se rechaza (`domain_conflict`).
  La entrada se conserva marcada como "Restaurada".
- **Descartar entrada** (escribe el nombre): solo elimina la entrada del
  inventario.

Para protegerla de nuevo, activa HA desde la página de la VM (siguen aplicando
las comprobaciones de elegibilidad). No se ofrece restaurar en otro nodo: abre
el panel servido por ese nodo o restaura a mano.

Restauración manual (alternativa, p. ej. sin XML guardado). En un nodo, con
`<res>` el recurso DRBD y `<mnt>` el directorio donde estaban los ficheros de
la VM:

1. `drbdadm up <res>` (en los nodos que deban tener réplica).
2. `drbdadm primary <res>` en el nodo que ejecutará la VM.
3. Monta de nuevo el sistema de ficheros en `<mnt>` (el mismo punto de montaje).
4. `virsh define <mnt>/<nombre>.xml` (o recrea el enlace
   `/etc/libvirt/qemu/<nombre>.xml`) y `virsh start <nombre>`.

La restauración manual ejecuta cada orden en una shell root del host (no con
`nsenter` dentro del servicio WebKVM). Si una VM se restauró con v13 (montaje
solo dentro del espacio del servicio), desmóntalo antes ahí:
`nsenter -t $(systemctl show -p MainPID --value webkvm) -m umount <mnt>`.

Probado en vivo el 2026-12-25 por la API: la captura, el rechazo
`drbd_peers_down` sin cambios hasta levantar la otra réplica y la restauración,
con la VM en marcha y sus datos.

Una carga bajo HA tiene su estado de energía en Pacemaker: usa Mover, no
Migrar; la API responde `409 pacemaker_managed` a los botones de energía
normales.

### 8.2 Ediciones seguras: flujo de mantenimiento

1. "Iniciar mantenimiento" (ventana de 15 min, 1 h o 4 h): Pacemaker deja de
   reaccionar a la carga.
2. Edítala. Incus: desde su página. KVM: apágala antes, edítala y nunca la
   redefinas a mano.
3. "Terminar mantenimiento": Pacemaker la recupera y comprueba que arranca. Si
   no arranca, puede que la configuración editada sea incorrecta.

Si la ventana caduca no se reactiva nada automáticamente: solo aparece el aviso
`workload_unmanaged_expired`. Estado: **solo simulado**.

### 8.3 Requisitos de Incus

- Disco raíz en un pool `linstor` o `ceph` (también se acepta `cephfs`).
- La red de cada NIC (perfil o instancia) debe existir en TODOS los miembros.
  Hallazgo real: el perfil `default` usaba `vmbr0`, que existía solo en un
  miembro, así que un contenedor movido fallaba con
  `Parent device "vmbr0" doesn't exist`.
- `boot.autostart=false` (al activar HA se pone solo).
- `cluster.healing_threshold=0`: Pacemaker es el único cerebro. La API se niega
  a activar el healing nativo (`409 healing_managed_by_pacemaker`) y solo acepta
  0. Hallazgo real: un umbral residual de 60 s evacuaba miembros por su cuenta.

Perfil portable recomendado usado en el entorno de pruebas (macvlan sobre `eth0`, que
existe en los tres miembros y da dirección en la LAN; adapta la NIC padre a tu
hardware). El perfil `default` del entorno de pruebas no se tocó:

```bash
incus profile create ha-lan
incus profile device add ha-lan eth0 nic nictype=macvlan parent=eth0 name=eth0
incus profile device add ha-lan root disk path=/ pool=ha-shared
incus launch IMAGEN NOMBRE -p ha-lan       # un contenedor con él arrancó en los 3 miembros
```

La solución que ofrece la UI por el mismo motivo es una red gestionada de todo
el clúster (`incus network create ha-net --target MIEMBRO` en cada miembro y
luego `incus network create ha-net`); esa vía no se ejecutó en vivo.

### 8.4 Nombres de recursos y agente

KVM: clon `ha-kvm-<nombre>-data-clone`, grupo `ha-kvm-<nombre>-grp` (`-fs` +
VM). Incus: una primitiva `ha-incus-<proyecto>-<nombre>` de
`ocf:webkvm:incus` (ver sección 12). Los recursos llevan los meta
`webkvm-kind`, `webkvm-name`, `webkvm-project`; los ids nunca se interpretan.
Las restricciones propias son `webkvm-loc-*` / `webkvm-anti-*` / `webkvm-col-*`;
solo esas se borran.

### 8.5 Resumen de la API (`/api/ha`, admin, módulo activo)

| Método y ruta | Para qué |
|---|---|
| `GET /workloads`, `GET /workloads/{kind}/{name}` | Listar y detalle (`kind` = `kvm` o `incus`) |
| `POST /workloads/{kind}/{name}/enable` | Activar (`dry_run`, `allowed_nodes`, `preferred_node`, ...) |
| `DELETE /workloads/{kind}/{name}?mode=stop\|pause\|forget` | Desactivar |
| `PUT .../placement`, `POST .../move`, `POST .../clear-failcount` | Ubicación, mover, borrar fallos |
| `POST .../maintenance` `{action: begin\|end, ttl_s}` | Ventana de mantenimiento |
| `POST /workloads/bulk` | Activar/desactivar en bloque |
| `DELETE /workloads/kvm/{nombre}?mode=stop&accept_unrestorable=true` | Liberar sin entrada restaurable (explícito) |
| `GET /released` | VMs KVM liberadas (sin XML en la respuesta) |
| `POST /released/{nombre}/restore` `{confirm, start, node}` | Restaurar en el nodo que sirve el panel |
| `DELETE /released/{nombre}?confirm={nombre}` | Descartar solo la entrada del inventario |
| `GET /readiness`, `GET /fencing/evidence`, `POST /fencing/test` | Preparación y fencing |
| `POST /nodes/{name}/standby`, `.../unstandby` | Mantenimiento de nodo con guardas de quórum |

Claves de carga: `kvm:<nombre>`, `incus:<proyecto>/<nombre>`.

### 8.6 Poner el panel en HA y preparar una VM KVM

El HA de una VM KVM exige que el propio panel esté en HA: si no,
`control_plane_unhealthy` bloquea la activación. El panel pasa a tener una IP
virtual, y Pacemaker lo arranca en un solo nodo con sus datos en un volumen
DRBD. WebKVM no lo monta por ti. Son órdenes de root, y durante la copia de los
datos el panel está parado.

El ejemplo usa un recurso DRBD `wkdata` (`/dev/drbd8`), con copia en dos nodos
y ya formateado en ext4.

**Antes de empezar, saca de `/opt/webkvm` los ficheros de las VMs de esos
nodos.** Cuando el panel cambia de nodo, Pacemaker mata todo proceso que tenga
abierto algo de ese volumen, y con él la VM. Afecta a los discos e ISOs de los
pools predeterminados (`/opt/webkvm/pools`) y al CD de cloud-init. Mueve los
discos a un pool en otra carpeta y expulsa los CD, también en las VMs que crees
después. Para ver cuáles los usan:

```bash
for vm in $(virsh list --all --name); do
  virsh domblklist "$vm" | grep -q ' /opt/webkvm/' && echo "$vm"
done
```

Solo se conservan los datos de un nodo. Lo que haya en `/opt/webkvm` de los
demás (discos, usuarios, ajustes) deja de usarse.

1. En **Nodos**, registra todos los nodos del clúster, también el primero. Con
   el panel en HA, el nodo que lo sirve cambia.
2. Comprueba que los nodos con copia tienen los agentes de WebKVM:
   `ls /usr/lib/ocf/resource.d/webkvm` debe mostrar `webkvm` e `incus`. WebKVM
   los escribe al arrancar con el módulo instalado.
3. Para el panel en **todos los nodos con copia**. La unidad queda
   deshabilitada: desde ahora la arranca Pacemaker.

   ```bash
   systemctl disable --now webkvm
   ```

4. En el nodo cuyos datos quieres conservar, cópialos al volumen:

   ```bash
   drbdadm primary wkdata
   mkdir -p /mnt/wkdata && mount /dev/drbd8 /mnt/wkdata
   rsync -aHAX /opt/webkvm/ /mnt/wkdata/
   umount /mnt/wkdata && drbdadm secondary wkdata
   ```

5. En todos los nodos con copia, aparta los datos locales y deja vacío el punto
   de montaje. No borres `/opt/webkvm.local` hasta comprobar el resultado:

   ```bash
   mv /opt/webkvm /opt/webkvm.local && mkdir -m 755 /opt/webkvm
   ```

6. En un nodo, crea los recursos. `clone-max` es el número de nodos con copia, y
   la última línea se repite por cada nodo sin copia:

   ```bash
   pcs resource create webkvm-data ocf:linbit:drbd drbd_resource=wkdata \
     promotable promoted-max=1 promoted-node-max=1 clone-max=2 clone-node-max=1 notify=true
   pcs resource create webkvm-fs ocf:heartbeat:Filesystem device=/dev/drbd8 \
     directory=/opt/webkvm fstype=ext4 --group webkvm-cp
   pcs resource create webkvm-vip ocf:heartbeat:IPaddr2 ip=VIP cidr_netmask=24 --group webkvm-cp
   pcs resource create webkvm-app ocf:webkvm:webkvm --group webkvm-cp
   pcs resource meta webkvm-cp resource-stickiness=100
   pcs constraint colocation add webkvm-cp with Promoted webkvm-data-clone score=INFINITY
   pcs constraint order promote webkvm-data-clone then start webkvm-cp
   pcs constraint location webkvm-data-clone avoids NODO_SIN_COPIA
   ```

7. Entra por `https://VIP:8080`. El panel "Cargas HA" ya no debe mostrar
   `control_plane_unhealthy`.

El grupo se llama `webkvm-cp`; si usas otro nombre, ponlo en `ha.cp_group`. Los
discos de las VMs no van en este volumen: cada VM necesita su propio recurso
DRBD.

**Preparar la VM.** Monta el volumen DRBD de la VM (por ejemplo en `/srv/ha`),
crea ahí un pool de tipo directorio y pon en él todos sus discos. Después:

1. Apaga la VM y expulsa el CD de cloud-init, que solo existe en un nodo
   (`cd_not_on_replicated_storage`).
2. Lleva su definición al volumen:

   ```bash
   mv /etc/libvirt/qemu/web.xml /srv/ha/web.xml
   ln -s /srv/ha/web.xml /etc/libvirt/qemu/web.xml
   ```

3. Activa "Alta disponibilidad" en la VM. WebKVM solo usa los nodos que tienen
   copia del volumen; mover la VM a otro responde `409 node_not_allowed`.

Validado en vivo el 2026-12-25 con tres nodos Debian 13 y DRBD 8.4 en dos de
ellos: tras tirar el nodo activo, el panel volvió en 23 s y la VM en 32 s, con
sus datos.

## 9. Resultados de validación

Resultados de un entorno de pruebas de tres nodos. Build 0.1.12 del
2026-11-12. Muestran comportamiento, no capacidad de producción.

| Prueba | Resultado |
|---|---|
| Standby del nodo que ejecuta el plano de control | Plano de control de vuelta en otro nodo en ~4 s; las VIPs respondieron, DRBD UpToDate |
| Cuelgue de un nodo (sysrq) sin el plano de control | Aislado en ~18 a 20 s, reiniciado por el watchdog, quórum 2/3 todo el rato, sin failcounts después |
| VM KVM HA (grupo `kvm-ha` existente, no creado con la UI nueva) | Recuperada tras el fencing |
| Contenedor Incus con `ocf:webkvm:incus` tras caída de un nodo | Fencing en ~18 s, arranque a ~31 s, `incus move` con el miembro de origen APAGADO, RUNNING a **~59 s** |
| Fallo local de un contenedor Incus HA (`stop --force`) | Recuperado en ~15 s, failcount 1 |
| `pcs resource move` de un recurso Incus | 10 s y 12 s |
| Movimiento Incus entre miembros EN LÍNEA, como recurso Pacemaker | ~5 s |
| `ocf-tester` sobre un contenedor desechable (pool LINSTOR) | PASS |

Las pruebas de Incus usaron una instancia desechable como recurso Pacemaker
creado a mano, no con el interruptor "Alta disponibilidad".

## 10. Límites conocidos y qué no está validado en vivo

La validación se cita con su entorno: todo lo anterior se validó en **tres
Ubuntu VMs bajo Proxmox** salvo que se indique otra cosa; un lab de VMs no
puede validar honestamente el fencing con watchdogs de hardware real.

Validado en vivo en ese lab (v0.1.12): failover por standby, dos eventos de
fence reales (kernel panic), el agente OCF de Incus, HA por carga vía API
del producto (10/10), SSH gestionado con rotación/test/rollback, edición
remota de VMs y consola noVNC con navegador real.

### 10.1 Resultados de lab de la Fase 0 (v0.1.14-fix02, 2026-11-26)

Tres VMs Ubuntu 24.04 en Proxmox VE 9.3.1 (`qm`), VMIDs 101/303/117,
WebKVM `v0.1.14-fix02`. Fencing: SBD solo por watchdog (`SBD_DEVICE=""`),
`i6300esb,action=reset` en cada VM — sin `fence_pve` y sin dispositivo de
bloques compartido. Evidencia completa: `/tmp/opencode/phase0-evidence.md`.

| Prueba | Resultado | Evidencia |
|---|---|---|
| 0.1 Formación con asistente (×2) | **PASS** | El asistente de la API formó dos veces el clúster de 3 nodos `webkvm-ha`; logs en `/tmp/opencode/stage2-pass{1,2}-*.log`; el clúster anterior de 17 recursos se destruyó intencionadamente en la prueba |
| 0.2 Fence real (partición de red) | **PASS** | Regla nft descartó UDP 5405 en el nodo 117; disparó el watchdog `i6300esb`; historial de fencing de `pcs`: `reboot of node3 successful, completed='2026-11-26 22:47:19Z'`; uptime del nodo `up 3 min` tras el fence |
| 0.3 Sin split-brain | **PASS** | Un único propietario de `phase0-vip` en todo momento; eventos de fencing en serie; DRBD parado (seguro) |
| 0.4 Migración A→B→A | **PASS** | `phase0-vip` movida dev→ubuntu→dev; confirmado por el estado del clúster al finalizar |
| 0.5 Hard-kill | **PASS** | `qm stop 101` desde el host PVE; `qm status 101: stopped`; Pacemaker hizo fence del nodo ausente; VIP retenida en `node1`; quórum 2/3 todo el rato |
| 0.6 Partición de red | **PASS** | Igual que 0.2; regla nft 5405/drop eliminada automáticamente tras 120 s (confirmado limpio al re-comprobar) |
| 0.7 Reincorporación y convergencia | **PASS** | `qm start 101`; 3/3 en línea en <70 s; sin acciones fallidas; `phase0-vip Started node1` |

**Limitaciones de esta ejecución en lab**:
- SBD solo por watchdog: `pcs stonith fence NODO` sobre un nodo sano no lo
  reinicia. La partición de red (0.6) es el único disparador fiable. Con
  `fence_pve` o un agente BMC obtienes un apagado real y puedes usar el botón
  "Probar el fencing" de la UI.
- `qm snapshot` no está disponible en discos `.raw` en almacenamiento `dir`. La
  puerta de recuperación usó `vzdump` en su lugar (backups de 7.8 G / 7.5 G /
  6.1 G en `/var/lib/vz/dump/`).
- Los recursos DRBD (`webkvm_data`, `kvm_data`, `ha_test_01`) están **parados**
  después de que la prueba de formación del asistente destruyera la
  configuración del clúster anterior. Los datos están en disco y en vzdump.
  Reconstruirlos es decisión del usuario; no intentes arrancarlos de nuevo.
- La prueba de formación se hizo contra la API de WebKVM, no desde el asistente
  de la UI (navegador). El camino de código del asistente es el mismo; la UI en
  sí no se probó a golpe de clic.
- Sin `qm snapshot` en discos raw — solo existen backups vzdump como puerta de
  recuperación.
- Solo entorno de lab: no son watchdogs hardware reales ni red de producción.

### 10.2 Resultados de lab de la Fase 1 (API `pcs host auth` + join de nodo, 2026-11-27)

Los tres nodos corrieron sobre una **red NAT creada a propósito para la prueba**
(`10.0.0.0/24`, puerta de enlace `10.0.0.1` en el host PVE), aislada de la LAN de
casa y con direccionamiento propio; la validación pasó sobre ella. Las
direcciones que aparecen debajo son esa red de prueba, no la topología de
producción.

Mismo lab de 3 VMs Ubuntu 24.04 (`node1`, `node2`,
`node3`, `pcs 0.12.1`, `corosync 3.1.9`, `pacemaker 3.0.1`), con
`auto_tie_breaker=1` activado en `corosync.conf` (necesario para SBD al reducir
de 3 a 2 nodos) y entradas ring0 en `/etc/hosts` (`10.0.0.10`–`.12`) para
coherencia DNS. Evidencia completa: `/tmp/opencode/phase1-evidence.md`.

| Prueba | Resultado | Evidencia |
|---|---|---|
| API `POST /api/modules/ha/cluster/auth` | **PASS** | `pcs host auth -u hacluster` vía `OSCommandRunner.RunPTY` (espera `Password:`, desactiva `ECHO` del PTY) autenticó los 3 hosts (`HTTP 200`); `0` filtraciones de credenciales en `journalctl`, `audit.log` y `pcsd.log` en los 3 nodos |
| API `POST /api/modules/ha/cluster/nodes` (join del 3.er nodo) | **PASS** | Tras retirar `node3` de forma ordenada (`2/2` en línea), el job de API `job_1795813824044844956` superó los 8 preflights bloqueantes (incl. sonda `/remote/check_host` y backup de CIB/corosync), ejecutó `pcs cluster node add node3 addr=10.0.0.12 --start --enable` y convergió a `3/3` en línea con quórum |
| Cero reinicios de recursos durante el join | **PASS** | `phase0-vip` permaneció `Started node1` con `last-rc-change="Fri Nov 27 20:52:55 2026"` (`call="6"`) sin cambios en el paso 7 (remove), paso 8 (join) y paso 9 (reintento); cero acciones fallidas |
| Reintento idempotente (`POST .../nodes`) | **PASS** | La misma `idempotency_key` devolvió el `job_1795813824044844956` existente; repetir la llamada sin clave lanzó `job_1795813846503607441` (`idempotent: true`, todos los pasos omitidos, sin entrada duplicada en `corosync.conf`, sin reinicio de recursos) |

**Limitaciones de esta ejecución de la Fase 1**:
- `POST /api/modules/ha/cluster/auth` y `POST /api/modules/ha/cluster/nodes` se
  ejecutaron contra la API HTTP de WebKVM; el formulario UI `ClusterNodeJoin` se
  verificó con tests Vitest/DOM (`clusterJoin.dom.test.js`) pero no a golpe de
  clic en un navegador.
- Solo se probó en vivo añadir un único nodo en Ubuntu 24.04 (`pcs 0.12.1`); la
  retirada ordenada de un nodo por UI/API corresponde a la Fase 3a.

### 10.3 Resultados de lab de la Fase 2 (máquina de estados del clúster derivada del servidor, 2026-11-28)

Mismo lab de 3 VMs Ubuntu 24.04 (`node1` `.10`, `node2` `.11`,
`node3` `.12`) con el binario de Fase 2 desplegado en `.10`
(`webkvm 0.1.14-fix02-1-gafa6fd7`, compilado `2026-11-28T03:17:18Z`, copia en
`/usr/local/bin/webkvm.pre-phase2.bak`). Evidencia completa:
`/tmp/opencode/phase2-evidence.md`.

| Prueba | Resultado | Evidencia |
|---|---|---|
| Estado `formed` en vivo (`GET /api/modules/ha/cluster/status`) | **PASS** | `cluster_state.state="formed"`, `nodes_online=3/3`, `quorum=true`, `allowed_actions=["auth_hosts","join_node","remove_node","standby_node","fence_test","view_diagnostics"]` |
| Estado `degraded` en vivo + recuperación (`systemctl stop/start pacemaker` en `.12`) | **PASS** | `cluster_state.state="degraded"`, `reasons=[{"code":"node_offline","text":"offline cluster node(s): node3"}]`, `allowed_actions=["view_diagnostics"]`; `POST /api/modules/ha/cluster/nodes` rechazado con `409 action_not_allowed`; recuperación limpia a `formed` (`3/3` en línea, `phase0-vip Started node1`) tras arrancar |
| Estado `unknown` fail-closed (`pcs` inalcanzable vía costura inyectable `CommandRunner`) | **PASS** | `cluster_state.state="unknown"`, `reasons=[{"code":"pcs_unreachable"}]`, `allowed_actions=["view_diagnostics"]`; mutaciones (`setup`, `auth`, `nodes`, `fencing/test`, `standby`) rechazadas con `409 action_not_allowed` (nota: parar solo `pcsd` en `.10` deja operativos `pcs status xml` / `crm_mon` locales, por lo que `cluster_state` sigue en `formed`) |
| Suites unitarias/API de backend y vet | **PASS** | `go test -short ./internal/ha/... ./internal/api/... ./internal/sysutil/...` y `go vet` en verde (incl. `TestFencingRefusedWithoutQuorumOrThreeNodes` y `TestClusterStateStatusAndEnforcement`) |
| Cableado UI frontend, i18n y tests DOM | **PASS** | `ClusterStateBadge.svelte` conectado en `ClusterModuleCard`, `ClusterWizard`, `ClusterNodeJoin`, `HaNodeOps`; `check-i18n.sh` (`en=es=ca=5436`), `check-undefined-components.sh`, `npm test` (40/40, 394 tests), `npm run test:dom` (44/44, 382 tests incl. `clusterStateLifecycle.dom.test.js` 6/6) |

**Limitaciones de esta ejecución de la Fase 2**:
- No se realizó recorrido con clics en un navegador real; el bloqueo por estado
  de `ClusterModuleCard`, `ClusterWizard`, `ClusterNodeJoin` y `HaNodeOps` se
  verificó mediante tests happy-dom de Vitest (`clusterStateLifecycle.dom.test.js`).
- El botón `remove_node` en `ClusterWizard` está condicionado por
  `allowed_actions` y en ese punto mostraba la guía CLI previa a Fase 3a
  (`pcs cluster node remove`); la retirada automatizada desde la web
  corresponde a la Fase 3a.
- El binario de la Fase 2 se desplegó solo en `.10` (`.11` y `.12` sin tocar).

### 10.4 Resultados de lab de la Fase 3a (retirada ordenada de nodo por API/UI, 2026-11-28)

Mismo lab de 3 VMs Ubuntu 24.04 (`node1` `.10`, `node2` `.11`,
`node3` `.12`) con el binario de Fase 3a desplegado en `.10` y
`.11` (`webkvm 0.1.14-fix02-1-gafa6fd7`, compilado `2026-11-28T06:50:19Z`,
copias en `/usr/local/bin/webkvm.pre-phase3a.bak`; `.12` sin tocar). Evidencia
completa: `/tmp/opencode/phase3a-evidence.md`.

| Prueba | Resultado | Evidencia |
|---|---|---|
| Suites unitarias/API herméticas de backend y vet | **PASS** | `go test -short ./internal/ha/... ./internal/api/...` y `go vet` en verde (incl. `TestRemoveClusterNode_*`, `TestRemoveHAClusterNodeEndpoint_*` y `TestRouter_HAMutationRoutes_RefuseProxmoxManaged`) |
| UI frontend, i18n y tests DOM | **PASS** | `ClusterNodeRemove.svelte` + `clusterRemove.js` conectados en `ClusterWizard.svelte`; `check-i18n.sh` (`en=es=ca=5490`), `check-undefined-components.sh`, `npm test` (41/41, 397 tests), `npm run test:dom` (45/45, 387 tests incl. `clusterRemove.dom.test.js` 5/5) |
| `DELETE /api/modules/ha/cluster/nodes/node3` en vivo: confirmación y preflight DRBD fail-closed en `.10` | **PASS** | El `GET /api/modules/ha/cluster/status` previo confirmó `formed` (`3/3` en línea, `remove_node` permitido); `confirm` erróneo rechazado con `400 confirmation_required`; `confirm` exacto lanzó `job_1795848674912621234`, pasó `preflight_node_online` y `preflight_no_workloads` y rechazó en `preflight_drbd_redundancy` (`storage_redundancy_risk`: retirar `node3` dejaría solo 1 réplica `UpToDate` superviviente para `linstor_db`, requiere `>=2`) con cero mutaciones en el clúster; `3/3` en línea y `phase0-vip` intacta (`last-rc-change="Fri Nov 27 20:52:55 2026"`, `call="6"`) |
| `DELETE /api/modules/ha/cluster/nodes/node1` en vivo vía API HTTPS de `.11` | **PASS** | Tras `pcs resource move phase0-vip node2` (`last-rc-change="Sat Nov 28 06:54:52 2026"`, `call="6"`), `.10` y `.11` informaron `formed` (`3/3` en línea) y `.10` no alojaba cargas activas ni riesgo para réplicas DRBD supervivientes (`linstor_db` con 2 `UpToDate` en `.11`+`.12`); `DELETE .../nodes/node1` lanzó `job_1795848947478114203`, superó los 8 pasos (incl. backup `/opt/webkvm/ha-backups/pre-remove-node1-20261128T065548.759Z`, `pcs cluster node remove node1`, sonda de nodo limpio), dejó `2/2` en línea (`node2`, `node3`) con quórum, `.10` limpio (`/etc/corosync/corosync.conf` ausente, CIB vacío, `pacemaker`/`corosync`/`sbd` inactivos) y `phase0-vip` intacta (`last-rc-change="Sat Nov 28 06:54:52 2026"`) |
| Reintento idempotente (`DELETE .../nodes/node1`) | **PASS** | Repetir `DELETE` con `"idempotency_key":"phase3a-e2e-node1"` devolvió `HTTP 202` con el `job_1795848947478114203` existente (`status: "done"`), cero jobs nuevos y cero efectos secundarios (`2/2` en línea, VIP sin cambios) |
| Reincorporación de ida y vuelta (`POST .../auth` + `POST .../nodes` para `node1` vía `.11`) | **PASS** | `POST /api/modules/ha/cluster/auth` (`HTTP 200`) + `POST /api/modules/ha/cluster/nodes` (`job_1795849059661319418`) superaron los 11 pasos (backup `/opt/webkvm/ha-backups/pre-join-node1-20261128T065742.625Z`, `pcs cluster node add node1 addr=10.0.0.10 --start --enable`), convergieron a `3/3` en línea (`formed`), `phase0-vip` intacta (`last-rc-change="Sat Nov 28 06:54:52 2026"`), `0` filtraciones de credenciales en los 3 nodos |

**Notas y limitaciones restantes**:
- El intento previo de retirada dirigido a `node3` desde `.10` fue
  **rechazado en `preflight_drbd_redundancy`** (`storage_redundancy_risk`) porque
  en `.10`, `linstor_db` (`drbdsetup status --verbose`) mostraba `node1`
  `UpToDate` con `.11` y `.12` `Connecting`/`DUnknown` (`1` réplica `UpToDate`
  superviviente < `2`), mientras LINSTOR (`10.0.0.30:3370`) también informaba
  `node1` `OFFLINE`/`EVICTED`, `linstor_db` e
  `incus-volume-26439be54d4d4485b77c2eaa9dbb0417` con solo 2 réplicas (`.11` +
  `.12`), y `ha_test_01` con su última réplica `UpToDate` en `.12`. Según las
  restricciones operativas, nunca se alteró ni se omitió la replicación
  DRBD/LINSTOR; cambiar el objetivo a `node1` (`.10`, cero réplicas
  DRBD/LINSTOR) vía `.11` permitió completar la prueba E2E de forma segura sin
  alterar DRBD.
- No se realizó recorrido con clics en un navegador real (`ClusterNodeRemove`
  verificado mediante tests happy-dom de Vitest).

### 10.5 Revalidación v0.1.15-fix01 (2026-12-02)

Mismo lab de 3 VMs Ubuntu 24.04 (`node1` `.10` HTTP, `node2` `.11`
HTTPS, `node3` `.12` HTTPS) tras reactivar `webkvm` en `.11`/`.12`
y desplegar el tag `v0.1.15-fix01` (`sha256: 00efd0117b749f756197fd63dcb420cfa736b9174291c37e65d89c3235d9e1c1`)
en los 3 nodos (`3/3` Online, con quórum, `phase0-vip` en `.11`). Evidencia
completa: `/tmp/opencode/lab-v0115-validation.md`.

| Prueba | Resultado | Evidencia |
|---|---|---|
| La VIP sirve la UI (`10.0.0.250:8080`) | **PASS** | Desde `.10`: `curl -kfsS https://10.0.0.250:8080/` devolvió `HTTP/2 200` (`2109` B, `<title>WebKVM</title>`) y `GET /api/health` devolvió `HTTP 200` con `"status":"ok","libvirt":"ok","version":"0.1.15-fix01"` |
| Join real con pinning TLS (`POST .../cluster/auth` + `POST .../cluster/nodes`) | **FAIL** | Bloqueado en Ubuntu 24.04 (`pcs 0.12.1`): `/var/lib/pcsd/known-hosts` en los 3 nodos solo contiene `dest_list` y `token` (sin `ssl_cert`, confirmado en `pcs/common/host.py`), por lo que `pinnedPCSDClient` falla cerrado en sondas reales a `pcsd` (`"pcsd TLS certificate is not pinned in known-hosts; re-run pcs host auth"`). Tampoco había credenciales `hacluster` y se evitó el ciclo remove+join para no dejar `node1` fuera del clúster al fallar `verifyTargetCannotRejoin` / el re-join por ausencia de `ssl_cert` |
| Join + remove concurrentes (`POST .../nodes` + `DELETE .../nodes/{name}`) | **PASS** | Lanzados en paralelo en `.10`: `POST .../nodes` (`node3`, no-op idempotente) devolvió `HTTP 202` en `1567.7 ms` (`job_1796226699700875221`); el `DELETE .../nodes/node3` concurrente devolvió `HTTP 409 cluster_operation_busy` en `1588.3 ms` sin cuelgue; `GET /api/jobs/job_1796226699700875221` respondió en `1.3 ms` |
| Disable del módulo HA con job en curso y en reposo (`PUT /api/modules/ha/disable` y `PUT /api/settings`) | **PASS** | Con `DELETE` `job_1796226719099299820` en ejecución (abortado de forma segura en `preflight_drbd_redundancy` por `storage_redundancy_risk`), tanto `PUT /api/modules/ha/disable` como `PUT /api/settings` con `acknowledgePacemakerRunning:true` devolvieron `HTTP 409 cluster_operation_busy` (`0.8 ms` / `1.1 ms`). En reposo: `{}` devolvió `409 PACEMAKER_RUNNING` (`12.6 ms`); con ack devolvió `200 {"enabled":false}` (`9.1 ms`) manteniendo activos `corosync`/`pacemaker`/`pcsd`/`sbd`; reactivado con `POST /api/modules/ha/enable` (`200`, `6.2 ms`) |
| Reintento idempotente (`POST .../cluster/nodes` con la misma `idempotency_key`) | **PASS** | `POST .../nodes` (`idempotency_key:"reval-v0115-idem-1"`) devolvió `HTTP 202` (`job_1796226675076331217`, finalizado `done`, `idempotent:true`); repetir la misma petición tras finalizar devolvió `HTTP 202` (`1448.8 ms`) con el mismo `job_id` (mientras seguía en vuelo, `AddHAClusterNode` devolvió `409 action_not_allowed` `join_job_running` porque `enforceAllowedAction` se ejecuta antes de comprobar `joinIdem`) |

**Limitaciones de esta ejecución de `v0.1.15-fix01`**: el join/remove real con pinning TLS no puede pasar en `pcs 0.12.1` porque `pcs` no escribe `ssl_cert` en `/var/lib/pcsd/known-hosts` (y no se disponía de la contraseña de `hacluster`), y no se realizó recorrido con clics en navegador.

### 10.6 Revalidación v0.1.16 — almacén de pins de pcsd (2026-12-02)

Mismo laboratorio de 3 VM Ubuntu 24.04, build local `0.1.16-rc1` (commit
`20257ef` + el almacén de pins) desplegado en los tres nodos con copia del
binario en `.pre-v0116-rc1`. Evidencia: `/tmp/opencode/lab-v0115-validation.md`
y los logs de los jobs citados.

| Prueba | Resultado | Evidencia |
|---|---|---|
| El borrado de nodo sigue funcionando con `pcs 0.12.1` | **PASA** | Desde `.11`: `DELETE /api/modules/ha/cluster/nodes/node1` con `confirm` lanzó `job_1796247063039263563`; el estado pasó de `formed` 3/3 a **2/2** con quórum, y `node1` quedó sin `corosync.conf`, con CIB vacío y `pacemaker`/`corosync`/`sbd` inactivos |
| Alta real con el certificado de pcsd fijado | **PASA** | `POST /api/modules/ha/cluster/nodes` (`node1`, `address=10.0.0.10`) lanzó `job_1796247194032700232`, terminó `done` al 100 % y el clúster volvió a **3/3** con quórum. `/opt/webkvm/pcsd-pins.json` (modo `0600`) contiene ya `node1=a1b2c3d4…`, aprendido en el primer sondeo porque el host ya estaba confiado en `known-hosts` |
| El preflight de coherencia DNS rechaza un nombre envenenado | **PASA** | El primer intento falló en `preflight_dns` con `explicit address 10.0.0.10 does not match forward DNS for node1 (203.0.113.5, 2001:db8::5, …)`: el dominio de búsqueda del lab (`example.com`) tiene ahora un registro público `node1`, así que el nombre corto resuelve a Internet. El preflight paró antes de cualquier mutación |

**Segunda pasada con el binario final `0.1.16-rc2`** (mismo lab, mismo día):

- `GET /cluster/status` devuelve ya `pcsd_pins` por nodo; en `.11` reportó
  `node1: true` (aprendido antes) y `false` para los dos nodos que nunca se
  habían sondeado desde ese host — el pin es estado local, no del clúster.
- Segundo borrado + alta de `node1` con el pin ya guardado: job de borrado
  `done` con `verify_removed` informando *"node node1 removed cleanly: 2/2
  surviving nodes online, quorum ok; target clean"* — es la ruta estricta (el
  pin existía, así que el par se verificó en vez de aprenderse).
- Reintentar el alta con la misma `idempotency_key` con el job en marcha
  devolvió `HTTP 202` con el **mismo** `job_id` (`job_1796250311483883541`) en
  lugar de `409 action_not_allowed`; el alta terminó y el clúster volvió a 3/3.

**Requisito del lab que cambia esta ejecución**: `/etc/hosts` en los tres nodos
incluye `10.0.0.10 node1`, `10.0.0.11 node2` y
`10.0.0.12 node3` (copia en `/etc/hosts.pre-v0116`). Sin eso el
alta se rechaza correctamente: los nombres del clúster no deben resolverse por
un comodín público.

**Limitaciones**: el pin es de confianza en el primer contacto por diseño (el
host ya estaba autenticado), así que esta ejecución demuestra que el pin se
*registra y se reutiliza*, no que se rechace un par distinto frente a un pin
preexistente — esa rama la cubre `TestPinnedPCSDClientFailsClosed`. No se repitió
`pcs host auth` porque no había contraseña de `hacluster`; se reutilizó el token
existente en `known-hosts`. Tampoco se hizo click-through en navegador (se usó
la API HTTP con un JWT de admin firmado localmente); la UI envía el mismo `host`
recortado a la autenticación y al alta, así que la clave del pin coincide, y el
flujo está cubierto por los tests happy-dom de `clusterJoin`/`clusterRemove`.


No probado en vivo (todavía):

- Debian 13, Rocky 8, RHEL con suscripción, una instalación por pacman desde
  repositorios oficiales en Arch (ningún paquete del stack es oficial allí),
  watchdogs hardware reales.
- La consola serie remota y SPICE (noVNC y la edición remota están validadas).
- Activar HA en una **VM KVM real desde la UI** (la pasada en vivo usó la API
  con cargas Incus), `cib-push --config`, operaciones en bloque.
- Los flujos de "Probar el fencing" de la UI (el SBD solo por watchdog los hace
  poco fiables; requiere `fence_pve` o BMC). Snapshots con discos. Restauración
  completa de la base LINSTOR.
- Recorrido con clics en navegador de la UI de formación de clúster, join de
  nodo y retirada de nodo.

Límites:

- Una instalación de prueba en un solo host no protege de perder ese host ni su
  SSD raíz.
- No hay migración en vivo de instancias Incus: mover es parar + arrancar.
- Crear un volumen LINSTOR nuevo de 3 réplicas exige los tres miembros en línea.
- Expulsar un nodo que ya está caído es solo por CLI: el flujo web comprueba el
  destino por SSH y rechaza un host inalcanzable. Usa
  `sudo pcs cluster node remove <nombre>` y limpia DRBD/LINSTOR a mano.
- Las rutas de clase L solo funcionan desde el WebKVM propio del nodo. Estado
  local por nodo: los planificadores de encendido/snapshot y las portadas
  están acotados por nodo (claves compuestas) desde la corrección de
  colisiones; el historial de métricas/alertas sigue indexado por nombre de VM
  y puede confundir VMs homónimas de distintos nodos en las vistas de flota
  (solo lectura, no se ejecuta ninguna acción en el nodo equivocado).
- No hay canal de alertas configurado: `webkvm-ha-health-check` solo escribe en
  el journal (añade `OnFailure=` a su unidad).
- Precedencia de configuración en tiempo de ejecución: en el primer arranque,
  `configstore` materializa los valores por defecto del esquema en `config.json`
  y `main.go` aplica `config.json` por encima de `config.Load()`, de modo que
  `server.bind_addr` y `server.port` en `config.json` prevalecen sobre las
  variables de entorno `BIND_ADDR` y `PORT` tras el primer arranque. La
  excepción es `server.incus_enabled`, cuyo valor por defecto inicial se
  siembra desde la configuración (`WEBKVM_INCUS_ENABLED`) antes de crear el
  almacén (ver también [DOCKER.md](../DOCKER.md)).

### 10.7 Alcance de v0.1.16-fix01 (2026-12-04)

Este parche solo cambia el actualizador desde código y Estado del sistema; no se modificó código específico de HA ni se volvió a probar en el laboratorio HA.

### 10.8 Modelo de identidad de pcsd (hallazgo #8 de la auditoría, sin publicar, pendiente de laboratorio)

Sustituye el pin aprendido en el primer contacto de 10.6. El protocolo procede
del código oficial de pcs (ClusterLabs/pcs v0.12.1, commit `89d9bfd`); **aún no
se ha validado con pcs/pcsd 0.12 reales**.

**Estado de validación (2026-12-05): NO-GO para declarar estable la HA global.**
Se preparó un laboratorio desechable de dos nodos, pero el operador lo detuvo
antes de ejecutarlo porque correría en el mismo host Proxmox que acababa de
reiniciarse. Las pruebas unitarias y de paquete aislado pasan; las comprobaciones
de laboratorio real al final de esta sección siguen abiertas. No declares la HA
estable hasta que pasen.

- **Raíz de confianza:** el SHA-256 del certificado de pcsd del nodo, leído en el
  propio nodo (`openssl x509 -in /var/lib/pcsd/pcsd.crt -noout -fingerprint -sha256`
  desde la consola o una sesión SSH ya verificada) e introducido por un
  administrador en **Añadir nodo**. WebKVM nunca aprende un pin de la red.
- **Almacén:** `DATA_DIR/pcsd-identities.json` (modo `0600`, versionado, escrito
  con bloqueo y compare-and-swap; un almacén corrupto falla cerrado y nunca se
  sobrescribe).
- **Autenticación asistida:** WebKVM ya no entrega la contraseña a
  `pcs host auth`, porque pcs 0.12 usa `SSL_VERIFYPEER=0`
  (`pcs/common/node_communicator.py`). En su lugar, WebKVM hace tres cosas:
  1. Antes de usar ninguna contraseña, verifica el pcsd del propio nodo. La
     dirección sale del `dest_list` del nodo local en `known-hosts` y la
     conexión se fija a `/var/lib/pcsd/pcsd.crt`.
  2. Envía `POST /remote/auth` (`username`/`password`) al destino por la conexión
     TLS fijada al certificado aprobado. Un certificado distinto rompe el
     handshake antes de escribir ningún byte de la petición. Rechaza
     redirecciones, respuestas distintas de 200 y tokens mal formados o
     demasiado grandes (más de 256 bytes).
  3. Registra el token con `POST /remote/known_hosts_change` del pcsd local
     (`data_json` con `known_hosts_add` y `dest_list` `[{addr, port}]`),
     autenticado con el token del propio nodo. pcsd lo guarda y lo sincroniza
     como `pcs host auth`. La identidad solo se aprueba si esto funciona.

  `pcsd_local_unavailable` indica que este nodo no está en su propio
  `known-hosts` o que su endpoint no presenta su `pcsd.crt`.
- **Sondeo de alta:** sin identidad aprobada devuelve `pcsd_pin_missing` antes
  de abrir ninguna conexión; el token solo viaja por una conexión TLS fijada a
  esa identidad (si no, `pcsd_pin_mismatch`).
- **Rotación:** una huella distinta se rechaza salvo que se marque «Sustituye el
  certificado aprobado»; el valor anterior queda en `previous_sha256`.
- **Migración:** `pcsd-pins.json` / `webkvm-pcsd-pins.json` y el `ssl_cert` de
  `known-hosts` no se modifican ni se usan como confianza. Tras actualizar,
  ejecuta **Añadir nodo** una vez por nodo con la huella leída en ese nodo.
- **Límites que siguen (de pcs, no de WebKVM):** tras el registro, pcs usa los
  tokens guardados por sus propias conexiones sin verificar certificados. Esto
  afecta a `pcs cluster node add` y a otros comandos del clúster
  (`node_communicator.py`: cookie `token` + `SSL_VERIFYPEER=0`) y, muy
  probablemente, también a la sincronización de known-hosts de pcsd (cliente
  Ruby no revisado). Un atacante en la ruta de la red del clúster aún puede
  capturar un token durante esas operaciones. Usa una red de clúster de
  confianza.
- **Pendiente de laboratorio real:**
  - Que pcsd acepte `known_hosts_change` autenticado con el token del nodo local
    (permiso FULL), tanto sin clúster como con clúster formado.
  - Que la entrada se persista y se sincronice.
  - Que el nodo local esté en su propio `known-hosts`.

### 10.9 Corte de validación para v0.1.17 (2026-12-05)

Alcance: rutas HA cambiadas en v0.1.17: guarda de identidad pcsd en los
movimientos de cargas (API, `409 pcsd_pin_missing`), estado de identidad por nodo
en la vista del clúster, preflights de alcance y autorresolución, aviso de versión
de pcs desde dpkg y fencing opcional en el setup (`stonith-enabled=false` salvo que
se pida SBD).

Entorno: dos VMs Debian 13 con pcs 0.12.0.2-1 formando un clúster de dos nodos
sobre un único host Proxmox, más una VM Debian 13 donde se ejecutaron el instalador
standalone de WebKVM y libvirt. Binario: compilado desde el árbol del candidato de
release, antes de los últimos commits de esta versión; el tag v0.1.17 no se ha
ejecutado como binario en el lab. No probado: pcs 0.12.1 (referencia del repo) y
cualquier segundo host físico.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Estado de solo lectura del clúster de lab formado | **Observado, no es prueba** | `pcs property config`: `stonith-enabled=false`; `pcs stonith status`: sin dispositivos de fencing; `stonith_admin -L`: 0 dispositivos; ambos nodos online, con quórum, 0 recursos |
| Preflight de alcance a cada peer planificado (TCP 2224) | **PASS** | Los dos peers del lab `peer_pcsd_port ok=true`; una dirección inalcanzable bloquea solo ese nodo |
| Preflight de autorresolución | **PASS en el caso de fallo** | En la VM del instalador con su `/etc/hosts` original, la comprobación falla como se diseñó. La dirección duplicada del mensaje se corrigió en esta versión |
| Persistencia de known-hosts tras el registro | **PASS (con salvedad)** | `known_hosts_change` en el clúster formado devolvió HTTP 200; la versión de known-hosts pasó de 4 a 5 en ambos nodos. Salvedad: la entrada ya existía, así que no prueba una entrada nueva |
| Contraseña incorrecta en `POST /remote/auth` | **Límite documentado** | pcsd responde HTTP 200 con token vacío, no 401. WebKVM trata el token vacío como `pcs_host_auth_failed` |
| `known_hosts_change` sin token | **PASS** | HTTP 401 `{"notauthorized":"true"}` |
| Arreglo de `/etc/hosts` tras reinicio | **NO validado** | En Debian 13, el módulo `update_etc_hosts` de cloud-init reescribió `/etc/hosts` al arrancar. `manage_etc_hosts: false` no lo impidió. Aplicar y revertir funciona; la persistencia sigue abierta |
| Instalador standalone en una VM limpia | **PASS** | `install.sh --dry-run` e instalación real; `/api/health` status ok, libvirt ok; smoke test superado (dominio en ejecución) |
| Rechazo por identidad en movimientos de cargas | **Solo tests unitarios y de API** | `TestMoveHAWorkloadRefusesUnapprovedTargetBeforePCS` registra cada comando y comprueba que ninguno se ejecuta tras el rechazo. No se ejercitó en el clúster de lab |
| Default de fencing opcional (`stonith-enabled=false`) | **Solo tests unitarios** | Secuencia de comandos fijada por tests. No se ejercitó con un setup sobre un clúster formado |
| Fencing (fence_pve o SBD) | **NO validado** | Nunca se ha configurado y probado un dispositivo de fencing en un clúster formado. `fence_pve` no está instalado en la máquina de desarrollo, así que sus nombres de argumentos no se contrastaron con `fence_pve -o metadata` |
| Suite automatizada completa | **PASS** | `go test -race ./...`; golangci-lint 0 issues; suites de frontend unitarias y DOM; comprobaciones de i18n y componentes |

Límites de esta ejecución:

- En el lab no hay segundo host físico, IPMI, PDU ni almacenamiento compartido. Por
  tanto no fue posible probar la pérdida de un nodo ni una partición de red.
- El clúster de lab tiene `stonith-enabled=false`, así que no reproduce el default
  anterior a v0.1.17 (`stonith-enabled=true` con SBD sobre softdog).
- Quórum de dos nodos sin desempate: no hay modo automático seguro. Solo failover manual.
- La retirada de nodos evacúa con `pcs node standby`, que evita la guarda de
  identidad. Es una excepción documentada, a enrutar por la guarda más adelante.

Veredicto para esta versión: **la guarda de colocación por identidad y el default
de fencing opcional están validados solo con tests unitarios y de API. El fencing
no está validado. No usar failover automático de HA en producción.**

### 10.10 Corte de validación para v0.1.17-fix01 (2026-12-07)

Alcance: no se toca ninguna ruta HA. El parche hace opcionales `/etc/webkvm` y
los directorios de libvirt en la unidad systemd y recrea el directorio de
configuración antes de una actualización standalone. No cambia nada en
`backend/internal/ha`, en el módulo de clúster ni en los defaults de fencing.

Entorno: una VM Debian 13 desechable (KVM, 2 vCPU, 2 GB) en el host de
laboratorio, con el binario de release compilado desde esta rama y la unidad real
`scripts/webkvm.service`; libvirt 12.9 de `trixie-backports`.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| La unidad parcheada arranca sin `/etc/webkvm` ni `/var/lib/libvirt` | **PASS** | Servicio activo y `/api/health` devolvió 200 con `status: ok` y `libvirt: ok` |
| La unidad anterior falla sin el directorio de configuración | **PASS** | `ExecMainStatus=226`, `Failed to set up mount namespacing` |
| Crear el directorio recupera la unidad anterior | **PASS** | Activo y con salud tras `mkdir -p -m 0755 /etc/webkvm` y reiniciar |
| El actualizador standalone recrea el directorio y pasa la salud | **PASS** | Actualización real contra la release publicada: `update complete`, directorio creado, salud 200 |
| Un fallo de arranque forzado dispara la recuperación | **PASS** | El actualizador conserva el binario anterior, informa del reinicio fallido y el host se recupera |

Límites: una sola VM; no se reconstruyeron los paquetes deb/rpm para este cambio
y las comprobaciones de SMB y clúster son solo tests unitarios. El comportamiento
de HA no cambia y el failover automático sigue **sin validar**; esa puerta
continúa abierta.

### 10.11 Alcance de v0.1.18 (2026-12-07)

Alcance: no se toca ninguna ruta HA. La release cambia qué ocurre cuando un
administrador borra un equipo (su nombre queda retirado y la lista de grupos
heredada ya no da acceso), conserva el registro de propiedad de todo disco que
un borrado de VM mantiene, guarda la capacidad nueva al redimensionar un
volumen y toma la reserva de cuota de disco en los dos caminos de alta de VM.
También incluye la auditoría de objetivos táctiles y dos arreglos de tests y
esperas. No cambia nada en `backend/internal/ha`, en el módulo de clúster, en
los defaults de fencing ni en los agentes OCF.

Entorno: host de desarrollo, Debian 13, Go 1.26.9 y Node 22.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Tests unitarios y race del backend | **PASS** | `go test -race ./...`: 49 paquetes ok, salida 0 |
| Tests unitarios y DOM del frontend | **PASS** | 404 unitarios y 440 DOM |
| Vet, lint, formato y build | **PASS** | `go vet ./...` limpio, ESLint limpio, Prettier limpio, build Vite ok |
| i18n y componentes indefinidos | **PASS** | 5532 claves en en/es/ca, ningún componente indefinido |
| Puerta de release HA | **PASS** | `scripts/check-ha-evidence.sh 0.1.18` encuentra esta sección en los dos runbooks |

Límites: golangci-lint no pudo ejecutarse sin red en este host; CI lo ejecuta al
publicar. El comportamiento de HA no cambia y el failover automático sigue
**sin validar**; esa puerta continúa abierta.

### 10.12 Alcance de v0.1.18-fix01 (2026-12-07)

Alcance: no se toca ninguna ruta HA. El parche evita que un pool `dir` de Incus
muestre el espacio usado del sistema de ficheros del host como propio (la
tarjeta y la pestaña LXC dicen "uso no reportado" y las métricas omiten el
pool), deja intacto un pool de libvirt en marcha que pertenece a otra instancia
en vez de redefinirlo en el directorio de datos de este servidor, y registra
por qué falló un alta de pool. No cambia nada en `backend/internal/ha`, en el
módulo de clúster, en los defaults de fencing ni en los agentes OCF.

Entorno: host de desarrollo (Debian 13, Go 1.26.9, Node 22) y el host de
laboratorio para el despliegue.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Tests de backend de los paquetes afectados | **PASS** | `incus`, `libvirt`, `metrics` y `api` ok; `poolAllocation` y `poolPathConflict` cubiertos |
| Tests unitarios y DOM del frontend | **PASS** | 404 unitarios, 440 DOM; Prettier, ESLint, i18n y componentes indefinidos limpios |
| Tarjeta de pool y pestaña LXC en el host de laboratorio | **PASS** | Playwright: tres tarjetas con capacidad, Incus muestra "Uso no reportado", sin errores de consola tras el login |
| Segunda instancia con otro `DATA_DIR` | **PASS** | `pool_path_conflict` registrado para los dos pools; `virsh pool-dumpxml` sigue apuntando a `/opt` y ambos siguen activos |
| Un alta de pool fallida deja rastro | **PASS** | 500 más `pool_create_failed` con nombre, tipo, propósito, ruta y causa |
| Puerta de release HA | **PASS** | `check-ha-evidence.sh 0.1.18-fix01` encuentra esta sección en los dos runbooks |

Límites: el uso real de un pool `dir` de Incus exige recorrer el sistema de
ficheros y no está implementado; la tarjeta dice "uso no reportado" en vez de
inventarlo. El comportamiento de HA no cambia y el failover automático sigue
**sin validar**.

### 10.13 Alcance de v0.1.19 (2026-12-09)

Alcance: no se toca ninguna ruta HA. La 0.1.19 incorpora el repaso de seguridad
(durabilidad de sesión y autenticación, propiedad de volúmenes y cuotas, límites
de petición, sustitución de cloud-init, publicación atómica de appliances, TLS
verificado en la CLI), la sección de migración desde Proxmox VE y la pasada de
interfaz y accesibilidad. No cambia nada en `backend/internal/ha`,
`backend/internal/hainstall` ni `backend/internal/hostsched` (`git diff --stat`
sobre esas rutas está vacío); el único cambio cercano a HA es el test de
contrato del router, que sigue el nuevo cableado del handler.

Entorno: host de desarrollo (Debian 13, Go 1.26.9, Node 20.19.2) y el host de
laboratorio `192.0.2.10` con la build 0.1.19.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Tests de backend | **PASS** | `go test ./...` ok en todos los paquetes; `go vet` limpio; `golangci-lint` 0 incidencias |
| Tests unitarios y DOM del frontend | **PASS** | 452 unitarios, 468 DOM; ESLint, Prettier, i18n y componentes indefinidos limpios |
| Despliegue en el host de laboratorio | **PASS** | health, SPA, `/api/vms` y `/api/storage/browse` responden 200; `webkvm version` informa 0.1.19 |
| Flujos de autenticación contra el host de laboratorio | **PASS** | 22/22 comprobaciones de API: reglas de origen y JSON en el login, login TOTP y con código de respaldo con rechazo de repetición, límite de refresh, cambio de contraseña que invalida el MFA pendiente y revocación al cerrar sesión |
| Puerta de release HA | **PASS** | `check-ha-evidence.sh 0.1.19` encuentra esta sección en los dos runbooks |

Límites: no se ejecutó un corte de laboratorio nuevo porque las rutas HA no
cambian; el último corte real sigue siendo el §10.10 (v0.1.17-fix01). El
failover automático sigue **sin validar**.

### 10.14 Alcance de v0.1.20 (2026-12-11)

Alcance: no se toca ninguna ruta HA. La 0.1.20 hace que las copias dejen de
reportar éxito por trabajo que no hicieron (destino NFS/SMB cuya unidad no está
montada, subida SFTP/S3 parcial, restauración a la que le faltan ficheros de la
ejecución, ejecución incremental que descartaba contenedores en silencio, VM
cuyo disco se omitía), rechaza la aceleración 3D cuando el host no puede cargar
`libEGL.so.1` y reintenta la comprobación de versión de la tarjeta de
actualización del panel. `git diff` sobre `backend/internal/ha`,
`backend/internal/hainstall` y `backend/internal/hostsched` está vacío.

Entorno: host de desarrollo (Debian 13, Go 1.26.9, Node 20.19.2) y la instancia
desechable `pw-ui-020` (contenedor Incus en `192.0.2.10`, construida desde este
árbol con `make build VERSION=0.1.20`).

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Tests de backend | **PASS** | `go test -p 1 -race ./...` ok en todos los paquetes; `go vet` limpio |
| Tests unitarios y DOM del frontend | **PASS** | 452 unitarios, 473 DOM; ESLint, Prettier, i18n, cadenas en español incrustadas y componentes indefinidos limpios |
| Comprobaciones de instalador y actualizador | **PASS** | `test-installer.sh`, `test-updater.sh` y `test-ha-stack.sh` |
| Despliegue en el host de laboratorio | **PASS** | health y SPA responden 200 por TLS; Estado del sistema informa `v0.1.20` |
| Guardarraíl del destino de copia (B-07) | **PASS** | un destino NFS sobre una ruta sin montar falla el trabajo con `mount nfs at "…" before running the backup` |
| Actualizador del panel (modo release) | **PASS** | `v0.1.17-fix01` publicada → `POST /api/system/update` → `0.1.19` con el SHA-256 publicado; rollback con `webkvm.previous` y re-actualización; un `SHA256SUMS` falseado aborta sin tocar el binario |
| Puerta de release HA | **PASS** | `check-ha-evidence.sh 0.1.20` encuentra esta sección en los dos runbooks |

Límites: no se ejecutó un corte de laboratorio nuevo porque las rutas HA no
cambian; el último corte real sigue siendo el §10.10 (v0.1.17-fix01). El
failover automático sigue **sin validar**. SFTP, S3 y PBS no se han probado
contra servidores reales en esta versión; sus caminos quedan cubiertos por tests
con clientes falsos.

### 10.15 Alcance de v0.1.21 (2026-12-11)

Alcance: no se toca ninguna ruta HA más allá de los arreglos de formación del
clúster: la sonda de estado ignora el `corosync.conf` de fábrica y el CIB vacío,
la autenticación aparta el placeholder (con copia `.webkvm-backup`) y crea la
entrada propia de `known-hosts`, los nodos del clúster quedan exentos del jail
SSH (y los baneos heredados se retiran al arrancar), y la formación aparta el
placeholder en los miembros registrados por la SSH gestionada. El `git diff`
sobre `backend/internal/ha` se limita a esos ficheros.

Entorno: dos laboratorios de tres nodos en el host de laboratorio (`192.0.2.10`, KVM anidado,
watchdog `i6300esb`): Debian 13 (`192.0.2.11`–`192.0.2.13`) y Ubuntu 26.04.1
(`192.0.2.21`–`192.0.2.23`), WebKVM `0.1.21`.

| Comprobación | Resultado | Evidencia |
|---|---|---|
| Formación en Debian 13 por API | **PASS** | `3/3` nodos, quórum, `stonith enabled`; sin pasos manuales |
| Formación en Ubuntu 26.04.1 por API | **PASS** | `3/3`; `parked the distro corosync.conf on wk-u2, wk-u3` |
| Actualización desde un nodo roto (estado 0.1.20) | **PASS** | 0.1.20 respondía `pcsd_local_unavailable`; tras actualizar, auth + `hosts-fix` + setup formaron el clúster y aparcaron los dos peers |
| Ban heredado de un peer | **PASS** | un ban insertado a mano en nftables desapareció al reiniciar WebKVM; el clúster siguió con quórum; el API ya rechaza banear a un miembro |
| Migración en caliente sobre NFS | **PASS** | `virsh migrate --live` en 1,8 s, dominio `running` en destino |
| Pérdida de nodo (kernel panic) | **PASS** | reinicio por watchdog, nodo de vuelta en ~60 s, quórum mantenido |
| Verificación de restauración | **PASS** | la copia restaurada arrancó y `qemu-guest-agent` respondió en 24 s (`passed`), dominio desechable eliminado |
| Puerta de release HA | **PASS** | `check-ha-evidence.sh 0.1.21` encuentra esta sección en los dos runbooks |

Límites: la HA por carga sigue exigiendo DRBD (una caída de nodo no reinicia una
VM con discos en NFS/iSCSI); el fencing se probó solo con el watchdog virtual;
el failover automático sigue **sin validar**; dnf/pacman no se ejercitaron.

### 10.16 Alcance de v0.1.22 (2026-12-13)

Esta versión no toca rutas de HA (`git diff v0.1.21..HEAD -- backend/internal/ha` está vacío). Sigue vigente el corte de v0.1.21 de arriba; esta versión cubre interfaz, cadena de auditoría, controles de descarga de ISOs, PTY del terminal del host y soporte de invitado/clonado en Incus.

### 10.17 Alcance de v0.1.23 (2026-12-15)

Esta versión no toca rutas de HA (`git diff v0.1.22..HEAD -- backend/internal/ha` está vacío). Sigue vigente el corte de v0.1.21 de arriba; esta versión cubre la página de movimiento de clúster, el diálogo de migración KVM y consolas remotas en Multiconsola, errores accionables de migración/arranque, replicación de usuarios de clúster con fusión offline y tombstones, traspaso de propiedad de VM/discos al migrar, aplanado qcow2 en netfs e instalación de la CLI desde el actualizador.

### 10.18 Alcance de v0.1.23-fix01 (2026-12-18)

Este parche no toca rutas de HA (`git diff v0.1.23..v0.1.23-fix01 -- backend/internal/ha` está vacío). Es una actualización de seguridad del toolchain Go y de los módulos `golang.org/x/*`; siguen vigentes el alcance de v0.1.23 y el corte de v0.1.21 de arriba.

### 10.19 Alcance de v0.1.24 (2026-12-18)

- Avisos de caída o vuelta de un nodo, pérdida de quórum, fencing, conmutación, una carga que no arranca y problemas de DRBD, con el módulo Cluster/HA activo.
- Instalar Pacemaker en nodos Debian y Ubuntu nuevos deja un clúster vacío, y formar el de verdad fallaba con `cluster_exists`. El instalador y el asistente apartan ahora esos `corosync.conf` y CIB de fábrica; nunca tocan un clúster con recursos o con más nodos.
- El HA de una VM KVM funciona cuando su volumen DRBD está en menos nodos que el clúster: solo se usan los nodos con copia.
- Quitar un nodo comprueba sus copias DRBD también con DRBD 8.4, que no nombra al otro nodo.
- Los agentes OCF se escriben en cualquier instalación, no solo con los paquetes.
- El fencing no cambia.

Validado en un clúster real de tres nodos Debian 13 (Pacemaker, SBD, DRBD 8.4): formación desde cero, un nodo perdido por su watchdog y la toma de su carga, el panel en HA con IP virtual y una VM KVM en HA (8.6). Sigue vigente el corte de v0.1.21 de arriba.

### 10.20 Alcance de v0.1.25 (2026-12-27)

Esta versión no toca rutas de HA (`git diff v0.1.24..HEAD -- backend/internal/ha` está vacío). Sigue vigente el corte de v0.1.24 de arriba. Esta versión cubre redes nativas del host/libvirt/Incus con redes externas protegidas, el sysext Incus de ZimaOS compatible con los kernels 6.12 y 6.18 (SquashFS gzip y parser AppArmor 5 empaquetado), la consola serie de VM con frames binarios y ciclo de vida de stream corregido, el parseo de IDs y códigos 4xx del passthrough USB, las respuestas 409 de redes Incus duplicadas y las correcciones de validación de la tienda/LXC/copias en ZimaOS.

### 10.21 Alcance de v0.1.26 (2026-12-31)

Esta versión no toca rutas de HA (`git diff v0.1.25..HEAD -- backend/internal/ha` está vacío). Sigue vigente el corte de v0.1.24 de arriba. Esta versión cubre la liberación de baneos al desactivar el Jail, la ruta de actualización Docker/App Store y los respaldos de estado de servicios, el sondeo de capacidades del host con la URI de libvirt configurada explícitamente, el bootstrap de Incus de ZimaOS embebido con su estado en la UI, la reorganización de la documentación de ZimaOS, el coste de bcrypt reducido solo en tests y la detección de prefijos calculados en el comprobador i18n.

### 10.22 Alcance de v0.1.27 (2026-12-31)

El código de HA no ha cambiado desde v0.1.26. El 2027-01-01 probamos el agente `ocf:webkvm:webkvm` del paquete en dos VM desechables con Debian 12, quórum de Corosync y Pacemaker. Al poner el nodo activo en espera, el servicio pasó al otro nodo. Repetimos el traslado en sentido inverso. Tras cada traslado, `/api/health` por HTTPS devolvió 200 en el nodo activo y el servicio quedó inactivo en el otro. Al detener directamente el servicio activo, el monitor de 10 segundos detectó el fallo y Pacemaker lo reinició. La API volvió a responder con 200.

Cada VM usó su propio directorio de datos. El aislamiento forzoso de nodos (fencing) se desactivó solo en este laboratorio aislado. La prueba no cubrió continuidad de datos, IP virtual, pérdida de un nodo, fencing, almacenamiento replicado ni conmutación de invitados. Para esos casos sigue vigente la evidencia anterior de v0.1.24.

### 10.23 Alcance de v0.1.28 (2027-01-01)

Sin cambios en el código de HA ni en el agente OCF respecto a v0.1.27. Se conserva el alcance de las pruebas de §10.22. No se repitió la conmutación en esta revisión de seguridad.

### 10.24 Alcance de v0.1.28-fix01 (2027-01-02)

Esta revisión no toca rutas de HA (`git diff v0.1.28..v0.1.28-fix01 -- backend/internal/ha` está vacío). Sigue vigente el alcance de v0.1.28 de arriba; el parche refuerza el manejo de rutas del histórico de métricas y no cambia el comportamiento de HA.

## 11. Resolución de problemas

| Síntoma | Causa | Solución |
|---|---|---|
| UI en blanco o inalcanzable desde tu PC | Usaste una dirección privada del clúster | Usa la VIP de la LAN o el `ui_url` del nodo; rellena `ui_url` por nodo |
| `ssh_auth_denied` justo tras autorizar | Comando ejecutado con otro usuario o en otro nodo; permisos de `~/.ssh` o `authorized_keys`; el pool guardó un fallo anterior | Ejecuta el comando con el usuario del nodo registrado en `usuario@host`; revisa `chmod 700 ~/.ssh; chmod 600 ~/.ssh/authorized_keys`; pulsa "Probar conexión" otra vez (una prueba explícita ignora la caché de fallos) |
| `host_key_unpinned` | Huella del host nunca confirmada | "Comprobar huella del host", compara con `ssh-keygen -lf` y fija |
| `host_key_changed` | Nodo reinstalado, claves SSH regeneradas o un impostor | Si se reinstaló: revisa de nuevo y "Reemplazar huella fijada" tras verificar en el nodo. Si no: trátalo como un incidente de seguridad |
| `transport_unsupported` | Cliente libvirt sin el transporte configurado | Pon `cluster.libvirt_transport` a `libssh`, `libssh2` o `ssh` |
| `libvirt_unavailable` | `libvirtd`/`virtqemud` caído, sin `virt-ssh-helper`/`nc` | Arranca el demonio e instala el ayudante |
| Falla `incus move` o el movimiento HA | Instancia `RUNNING` en otro miembro en línea (el agente nunca la mueve), pool raíz local, miembro caído o `Parent device ... doesn't exist` | Para antes la instancia; usa un pool `linstor`/`ceph`; pon el miembro en línea; arregla la red de la NIC (abajo) |
| `Parent device "vmbr0" doesn't exist` | Una NIC de perfil usa un bridge que existe solo en un miembro | Usa el perfil `ha-lan` (8.3) o una red de todo el clúster; ajusta con `incus profile ...`/`incus config device ...` y arranca de nuevo |
| `nic_network_not_on_all_members` al activar | La misma causa, detectada antes de activar | Aplica los comandos de "Cómo solucionarlo" |
| Un miembro Incus aparece `Evacuated` | El healing nativo (o una evacuación manual) movió sus instancias | `incus cluster restore MIEMBRO`; asegúrate de que `cluster.healing_threshold` es `0` |
| `409 precondition_failed` al activar | Faltan requisitos del clúster | Lee `blockers`: normalmente ejecuta la prueba de fencing (sección 5) |
| `409 incus_healing_enabled` | El healing nativo está activo | `incus config set cluster.healing_threshold=0` |
| `watchdog_only_unreliable` | Fencing directo de un nodo sano con SBD solo watchdog | Usa "Simular un fallo" (5.2) |
| `host_auth_missing` en el asistente | Falta `pcs host auth` | Pon la contraseña de `hacluster` y luego `pcs host auth` (4.2); "Volver a comprobar" |
| `cluster_exists` | Ya hay un clúster configurado aquí | El asistente no lo tocará |
| Instalador sale con 12 / `units_active` | Hay una unidad del clúster en marcha que antes no lo estaba | Deténla y deshabilítala con el comando exacto mostrado |
| Instalador sale con 10 | Distro no soportada, experimental no aceptada, falta el repositorio HA o las bases de pacman | Sigue el paso manual mostrado y luego `webkvm-cli ha deps check` |
| `409 pacemaker_managed` | La carga pertenece a Pacemaker | Usa Mover/Pausar/Desactivar HA o `pcs` |
| `rotation_unverified` | La clave SSH nueva no la aceptan todos los nodos | Autorízala donde falla y "Probar todos los nodos" |

## 12. Topología de referencia y operación diaria

Arquitectura de clúster de 3 nodos de ejemplo (valida la topología en tu propio entorno).
En entornos de producción, distribuye los nodos entre hipervisores físicos,
dominios de fallo y fuentes de alimentación independientes.

### 12.1 Topología

| Pieza | Dónde |
|---|---|
| Clúster Incus | `node-a` (192.0.2.10), `node-b` (192.0.2.12), `node-c` (192.0.2.11) |
| Red privada | `198.51.100.10/.11/.12` en `eth1` |
| Controlador LINSTOR | VIP `198.51.100.30:3370`, promovido por `drbd-reactor` |
| Plano de control WebKVM | VIP privada `198.51.100.31:8080`; VIP de la LAN `192.0.2.13:8080` (`webkvm-vip-lan`) para tu PC |
| Datos WebKVM | DRBD `webkvm_data` (1 GiB, 3 réplicas) en `/opt/webkvm` |
| Disco de la VM HA | DRBD `kvm_data` (3 GiB, 3 réplicas) en `/var/lib/libvirt/images-ha` |
| Grupos Pacemaker | `webkvm-cp` (`webkvm-fs`, `webkvm-vip`, `webkvm-app`), `kvm-ha` (`kvm-fs`, `kvm-vm`) |

`node-a` puede quedar excluido de los grupos con una restricción de
localización si su almacenamiento local o cargas independientes no HA viven
bajo `/opt/webkvm` (por ejemplo `example-app` independiente). El plano de
control se identifica por el grupo de Pacemaker indicado en `ha.cp_group` (por
defecto `webkvm-cp`).

### 12.2 Comprobaciones diarias

```bash
pcs status                                   # quórum, recursos, fail counts
pcs resource failcount show
drbdsetup status                             # estado de disco y pares
curl -kfsS https://198.51.100.31:8080/api/health
curl -fsS http://198.51.100.30:3370/v1/nodes   # controlador y miembros Incus
systemctl list-timers webkvm-ha-health-check.timer
```

La página Nodos muestra lo mismo: `HA is active`, recursos de Pacemaker, flota
Incus (3/3) y avisos del clúster.

### 12.3 Mantenimiento

Sacar un nodo sin fencing (o usar los botones "Standby"/"Reanudar", que rechazan
un cambio que haría perder el quórum):

```bash
pcs node standby node-b        # los recursos pasan a node-c
# trabajar en el nodo y después
pcs node unstandby node-b
```

Pausar solo el servicio WebKVM:

```bash
pcs resource disable webkvm-app
pcs resource enable webkvm-app
```

Para reiniciar un miembro: standby, reinicio, esperar Incus/Corosync y
unstandby. Nunca `systemctl enable webkvm`: Pacemaker arranca la unidad solo en
el nodo que posee `webkvm-cp`.

Una VM bajo Pacemaker (por ejemplo `ha-test`) pertenece a Pacemaker. Se
gestiona con `pcs` o los controles HA, no con los botones de energía; la API
devuelve `409 pacemaker_managed` a propósito.

### 12.4 Prueba de failover (segura, sin apagar nodos)

```bash
t0=$(date +%s)
pcs node standby node-b
until pcs status | grep -q "webkvm-app.*Started node-c"; do sleep 2; done
echo "movido en $(( $(date +%s) - t0 ))s"
pcs node unstandby node-b
```

Validado en un entorno de pruebas: failover completado en ~8 s en cada sentido
para ambos grupos, incluido el arranque en frío de `ha-test`; el plano de
control se movió en ~4 s. Verificar después:

```bash
curl -kfsS https://198.51.100.31:8080/api/health
virsh domstate ha-test
```

### 12.5 Healing nativo de Incus

El healing nativo de Incus (`cluster.healing_threshold`) debe quedar
**apagado (0)**: evacúa miembros por su cuenta y pelea con Pacemaker. La API
solo acepta 0. Si un miembro se queda en estado `Evacuated`:

```bash
incus config get cluster.healing_threshold    # debe mostrar 0 (o vacío)
incus config set cluster.healing_threshold=0
incus cluster restore node-c
```

### 12.6 El agente `ocf:webkvm:incus`

El agente OCF `ocf:webkvm:incus` (`/usr/lib/ocf/resource.d/webkvm/incus`,
lo instala WebKVM) ejecuta una instancia Incus como recurso Pacemaker.
`start` la arranca en el miembro local, moviéndola antes en frío
(`incus move --target`) si está parada en otro miembro o su miembro está
caído; `stop` la para de forma ordenada y solo fuerza tras `stop_timeout`;
`monitor` la da por activa solo si está `RUNNING` en el miembro local. No hay
migración en vivo: mover es parar + arrancar.

Requisitos: pool remoto (`validate-all` rechaza drivers locales),
`boot.autostart=false`, `cluster.healing_threshold=0`, fencing operativo (el
agente confía en que Pacemaker ya ha hecho fencing del nodo anterior antes de
ejecutar `start` en otro).

Los paquetes lo traen, y WebKVM lo escribe en cualquier instalación en cuanto
el nodo tiene los paquetes del clúster.

Pruébalo **solo con una instancia de pruebas desechable** (ocf-tester la
arranca y la para varias veces):

```bash
ocf-tester -n x -o instance=NAME -o project=default /usr/lib/ocf/resource.d/webkvm/incus
```

Parámetros: `instance` (obligatorio), `project` (`default`), `stop_timeout`
(60 s), `move_wait` (90 s, tiempo que `start` reintenta el movimiento mientras
Incus sigue viendo en línea al miembro de origen).

Modelo de fallo: el agente nunca mueve una instancia en ejecución: si está
`RUNNING` en otro miembro en línea (o cuyo estado no se puede leer), `start`
falla con rc 1 y no se toca nada. Solo mueve instancias `STOPPED` o `ERROR`
(`ERROR` es lo que muestra un miembro perdido tras un fencing). Si el demonio
Incus no responde, `monitor` y `stop` fallan y Pacemaker hace fencing del nodo.
El harness offline es `sh packaging/ocf/test/run.sh` (67 escenarios, simulados).

### 12.7 Arranque tras un fencing

Los tres miembros llevan un drop-in de `systemd-networkd-wait-online` que solo
espera `eth1` con un timeout de 20 s. Sin él, un miembro fenced podía quedarse
colgado en el arranque por un `vmbr0` sin carrier y no arrancar Pacemaker. No
borres `/etc/systemd/system/systemd-networkd-wait-online.service.d/10-webkvm-ha.conf`.

### 12.8 Copias de seguridad

Recomendaciones de copia de seguridad externa y cifrada:

- Script: `/usr/local/sbin/webkvm-ha-state-backup`
- Destino: `/mnt/backup-share/webkvm-backups/`
- Contenido: `/opt/webkvm` (usuarios, configuración, tokens, claves TLS), CIB de
  Pacemaker, configuración DRBD/LINSTOR, tar de la base LINSTOR, versiones y
  estado.
- Cifrado: AES-256-CTR con clave en `/etc/webkvm-ha-backup.key` del host.
  **Si se pierde esa clave, ninguna copia se puede leer.**
- Retención: 14 días. Timer: `webkvm-ha-state-backup.timer`.
- Integridad: SHA-256 junto a cada fichero; descifrar y verificar cada
  archivo antes de darlo por bueno.
- Las copias de configuración de la aplicación excluyen `cluster-ssh/` (la
  clave SSH gestionada).

Ensayo de restauración (validado en un entorno de pruebas): copiar el archivo a un
miembro en standby, descifrar, extraer en `/tmp`, apuntar `DATA_DIR` a la copia,
arrancar un segundo `webkvm` en `127.0.0.1:18080` y consultarlo con
`webkvm-cli`. La instancia restaurada respondió health 200, listó `example-app` y
devolvió el usuario `admin`. Valida la restauración en tu entorno antes de
confiar en una copia.

La restauración completa de la base LINSTOR exige parar el controlador y el
recurso DRBD, así que debe tratarse como un procedimiento documentado de
recuperación ante desastres.

### 12.9 Recuperación ante desastre

1. Si `webkvm_data` se corrompe: `pcs resource disable webkvm-cp`, apartar el
   volumen antiguo antes de recrear el ext4, restaurar `/opt/webkvm` desde la
   copia y `pcs resource enable webkvm-cp`.
2. Si se pierde la base del controlador LINSTOR: restaurar el tar en
   `/var/lib/linstor` del primario DRBD y reiniciar `drbd-reactor`.
3. Si se pierden todos los hosts físicos o los pools de almacenamiento
   compartido, recupera a partir de las copias externas: re-aprovisiona los
   nodos, restaura la copia cifrada desde `backup-share` y reinicia el servicio.

### 12.10 Consideraciones operativas

- Asegúrate de que los nodos físicos cuenten con alimentación, discos e interfaces de red independientes para evitar puntos únicos de fallo.
- Las cargas no HA (por ejemplo instancias independientes de `example-app` con almacenamiento local) deben respaldarse de forma independiente según sus necesidades.

### 12.11 Actualizar WebKVM en un clúster HA

El botón **Actualizar** de la UI (`/#/status`) instala un binario en el nodo que
sirve el panel y reinicia su `webkvm.service` local. En un clúster HA esa unidad
la posee Pacemaker: el botón **no** actualiza el clúster y puede competir con el
recurso. Actualiza todos los nodos con la misma release.

Procedimiento rodante recomendado (el plano de control está caído mientras el
recurso está deshabilitado, así que anuncia una ventana de mantenimiento):

1. Copia `/opt/webkvm` y el CIB de Pacemaker; confirma que `pcs status` muestra
   quórum y ninguna acción fallida.
2. Deshabilita el recurso del plano de control y espera a que pare:
   ```bash
   sudo pcs resource disable webkvm-app --wait
   sudo pcs status
   ```
3. En **cada** nodo, instala el mismo binario. `/usr/local/bin` es local al
   nodo; `/opt/webkvm` es el volumen DRBD compartido y no debe recibir el
   binario. Desde el tarball de la release:
   ```bash
   sudo cp -a /usr/local/bin/webkvm /usr/local/bin/webkvm.previous
   sudo install -m 0755 backend/webkvm /usr/local/bin/webkvm.new
   sudo mv /usr/local/bin/webkvm.new /usr/local/bin/webkvm
   sudo install -m 0755 packaging/standalone/update.sh /usr/local/bin/webkvm-update
   ```
   O usa el asset directo `webkvm-0.1.13-linux_amd64` con el mismo `install`/`mv`.
4. Reactiva el recurso y verifica:
   ```bash
   sudo pcs resource enable webkvm-app --wait
   sudo pcs resource restart webkvm-app
   curl -kfsS https://<VIP>:8080/api/health
   webkvm version        # 0.1.13
   ```
   Repite `webkvm version` en cada nodo.
5. AppArmor: las VMs existentes se migran en el siguiente arranque, revert o
   borrado de snapshot gestionado por WebKVM; no hay que editar el XML. Las VMs
   gestionadas por Pacemaker las arranca Pacemaker, así que actualiza su XML solo
   si usas operaciones de snapshot de WebKVM sobre ellas.
6. Rollback: deshabilita el recurso, restaura `webkvm.previous` en cada nodo y
   vuelve a activarlo.

No uses el botón de la UI como actualizador del clúster. No ejecutes
`systemctl enable webkvm` en un miembro: la unidad la posee Pacemaker.
