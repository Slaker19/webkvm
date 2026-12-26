# Clúster de Nodos y Migración por Web (KVM + Incus)

WebKVM permite mover tanto **máquinas virtuales KVM** como **contenedores Incus** entre nodos directamente desde la interfaz web.

## 1. Requisitos previos

1. **Versiones alineadas** en ambos nodos (recomendado: Debian 13 `trixie`, QEMU `11.1.3` de `trixie-backports` fijado con `apt-mark hold` e Incus `6.0.4` nativo).
2. **Puente físico (`br0`)**: ambos nodos conectados al mismo segmento LAN. En hosts con OpenMediaVault (OMV), `br0` debe gestionarse desde OMV (`System → Network → Interfaces`).
3. **Emparejamiento de nodos y SSH**:
   - Registrar cada peer en **Nodos** (`qemu+ssh://root@<ip-peer>/system`).
   - Generar la clave SSH del clúster, autorizarla en `/root/.ssh/authorized_keys` del peer y pinnear su host key.
   - Añadir las IPs `/32` de los peers en la whitelist del jail de WebKVM para evitar autobloqueos entre nodos.
4. **Clúster Incus**:
   - Habilitar el clúster en el nodo que ya contiene instancias (`incus cluster enable`) y unir el segundo nodo (`incus admin init --preseed`) manteniendo el mismo nombre de pool (`webkvm-incus`).
5. **Almacenamiento compartido NFS (para migración KVM rápida `live` y en frío)**:
   - Exportar una carpeta por NFS (por ejemplo `/export/kvm-shared` en OMV con `rw,no_subtree_check,no_root_squash`).
   - Registrarla como pool `netfs` en WebKVM con la **misma ruta exacta** (`/mnt/kvm-shared`) en ambos nodos.

## 2. Migrar una VM KVM desde la web

1. Abre la VM en **Máquinas Virtuales → `<vm>`**.
2. Pulsa **Migrar a nodo** en la barra lateral.
3. Elige el nodo de destino.
4. Opciones:
   - **Migración en vivo (sin parada)**: marcada por defecto si la VM está en marcha.
   - **Almacenamiento compartido**: se detecta automáticamente si los discos están dentro de un pool `netfs` (como `/mnt/kvm-shared`). Si se desmarca en migración en vivo, los discos se copian por red y al terminar se borran los del origen, salvo que otra VM los use. Se rechaza si el destino ya tiene un fichero en la misma ruta.
   - **Migración en frío**: requiere **Almacenamiento compartido** marcado para que el destino vea la misma ruta de disco.
   - **Modelo de CPU**: si los dos hosts tienen CPUs distintas (por ejemplo distintos flags XSAVE), usa un modelo de CPU portable (como `qemu64` o un modelo común) en lugar de `host-passthrough` para que la migración en vivo funcione en ambos sentidos.
   - **Redes**: el destino debe tener un puente o una red con el mismo nombre que usa la VM. El diálogo lo comprueba al elegir el nodo y nombra la que falta.
5. Pulsa **Migrar**. El CD de cloud-init, los ajustes de UEFI y el TPM van con la VM. Si su disco depende de una imagen base que solo tiene el origen, esa parte se copia antes en el disco. No cierres la pestaña: la migración se cancela. Al terminar, la interfaz navega automáticamente a la VM en el nodo destino.
6. La **cuenta propietaria** de la VM se copia al destino si aún no existe allí (misma contraseña, rol, permisos, cuotas y TOTP; las cuentas locales existentes nunca se sobrescriben) y el destino vuelve a registrar la propiedad de los discos a partir de los metadatos de la VM.

### Cuentas de usuario del clúster

Con el acceso SSH gestionado entre nodos libvirt habilitados, los cambios de usuarios se replican automáticamente (alta, edición, baja, contraseña, rol, permisos, cuotas, listas permitidas, 2FA/TOTP y revocación de sesiones):

- Cada registro lleva una `revision` Lamport más el id del nodo de origen. Las bajas dejan un tombstone persistente, así que un nodo que vuelve tras una caída nunca resucita una cuenta borrada.
- Los cambios hechos sin conexión se fusionan en ambos sentidos al reconectar (`sync-state` / `apply` por SSH); gana la revisión más nueva y el id de nodo desempata de forma determinista.
- Las cuentas anteriores a la replicación que difieren entre nodos sin revisión **no se sobrescriben**: `webkvm-cli users sync` las lista en `conflicts`. Elige qué panel manda y ejecuta allí `webkvm-cli users promote <usuario...>` (o edita la cuenta) y vuelve a sincronizar.
- **Equipos** (`teams.json`, miembros) se replican con las mismas reglas de revisión y tombstones en un `teams-tombstones.json` aparte, así el acceso por grupo coincide en todos los nodos. Editar un equipo en el nodo autoritativo incrementa su revisión y resuelve el conflicto legacy.
- Los datos locales de cada nodo no se replican a propósito: passkeys/WebAuthn, subject OIDC, avatar y último inicio de sesión quedan en cada nodo.

## 3. Mover un contenedor o VM Incus desde la web

1. Abre la instancia en **Máquinas Virtuales → `<instancia>`**.
2. Pulsa **Mover a miembro** en la barra lateral.
3. Selecciona un miembro del clúster que esté en línea.
4. En **contenedores** y **VMs en pools locales** (`dir`), detén primero la instancia y muévela (Incus transfiere el volumen entre miembros).
5. La opción **Migración en vivo** en el diálogo de Incus solo se habilita para VMs Incus cuyo pool raíz sea compartido (`linstor`, `ceph`, `cephfs`, `netfs`).
