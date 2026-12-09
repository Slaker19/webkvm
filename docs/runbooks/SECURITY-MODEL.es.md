# RUNBOOK: Modelo de Seguridad y Auditoría

[**English**](SECURITY-MODEL.md) • [**Español**](SECURITY-MODEL.es.md)

Objetivo: documentar qué protege WebKVM, dónde se registra la actividad
y cómo un operador debe auditar el sistema. Complementa a
[SECURITY.md](../../SECURITY.md).

---

## 1. Autenticación y autorización

- **Sesiones**: JWT firmado (`JWT_SECRET`). Roles: `admin`, `operator`,
  `viewer`. Middleware `RequireRole`/`RequireAtLeast` en `internal/api`.
- **Rol vivo**: el middleware relee el rol del usuario del almacén en cada
  petición (y en los tickets de consola), así que degradar a un
  administrador, desactivar o borrar una cuenta surte efecto en la
  siguiente petición en vez de esperar a que caduque el token. `X-User` y
  `X-Role` solo los pone ese middleware; se descarta lo que envíe el
  cliente. Un rol que no se puede resolver se rechaza con 401.
- **Admin exento** de cuotas y ACLs de pool (diseño explícito).
- **API tokens** largos (Bearer) para scripting; se revocan de inmediato.
  Su rol es el rol vivo del dueño, no el del momento de crearlos; si falla
  la búsqueda del usuario, la petición se deniega.
- **Fallo cerrado**: la visibilidad de pools y la propiedad de volúmenes
  deniegan cuando no se pueden leer el almacén de usuarios, el registro del
  usuario o la entrada del volumen.
- **Equipos**: los grupos se guardan en `DATA_DIR/teams.json` y los
  gestiona el administrador (`/api/teams`). El acceso por grupo resuelve
  una membresía real; las listas heredadas `AllowedGroups` se migran una
  vez en el primer arranque. Para un nombre que existe como equipo, manda
  el equipo (quitar a un miembro revoca el acceso y un reinicio no lo
  restaura). Los equipos no llevan cuota.
<!-- coderabbit-ai-generated:v1 -->

<!-- coderabbit-ai-generated-section:v1:00010d3e9e1e97f281315368d8cc4ba6bf291e55527f6c069bd6812cfa54ded9 -->

- **Blacklist de tokens persistente**: las revocaciones sobreviven a los reinicios. El servidor lee el archivo anterior `revoked.json` y guarda las nuevas revocaciones en archivos privados (0600) en `revoked.json.d/` (0700). Cada registro se escribe de forma atómica y los registros corruptos se aíslan de forma individual. Incluye ambas rutas en las copias del directorio de datos. Antes de volver a una versión que solo lea `revoked.json`, rota la clave de firma de JWT para evitar que vuelvan a ser válidas sesiones revocadas.
- **Límite de renovación de sesión**: una renovación por minuto y por cuenta, independientemente de la credencial y la IP de origen. Si se supera el límite, el servidor devuelve HTTP 429 con `Retry-After` y la sesión actual no cambia.

<!-- /coderabbit-ai-generated:v1 -->
- **Rate limiting de login** por IP; CIDRs de confianza configurables
  (`WEBKVM_TRUSTED_RATELIMIT_CIDRS`).

## 2. Política de contraseñas

- Mínimo 12 caracteres; 3 de 4 clases de caracteres; sin contraseñas de
  una lista embebida de ~1.100 comunes; sin caracteres decorados
  (sustituciones tipo `p@ss`).
- Almacenamiento bcrypt (`password_hash`).
- Ficheros `admin-password.*` (0600) se eliminan **transaccionalmente**
  solo tras guardar el hash correctamente.

## 3. Controles de VM y appliance

- **Cuotas**: vCPU/RAM sobre VMs **en ejecución**; disco **global** por
  usuario (todos los pools). Un template instancia carga la cuota al
  **usuario que la instancia** (C-07). El disco queda reservado en proceso
  mientras dura el alta de una VM, así que dos altas simultáneas no pueden
  pasar la misma comprobación; el informe de cuota expone además un cubo de
  solo lectura `unassigned` con las instancias y discos que no pertenecen a
  ninguna cuenta.
- **ACL de pool por usuario** (`AllowedPools`): 403 para pools no
  permitidos; los admin siempre exentos.
- **Propiedad de volúmenes**: `DATA_DIR/volumes.json` registra el dueño y
  los grupos de cada volumen `pool/nombre`. Redimensionar, mover, montar
  un disco existente y el barrido de discos al borrar una VM exigen que el
  solicitante sea el dueño del volumen o comparta uno de sus grupos. Los
  volúmenes sin registrar usan la regla de montaje; uno suelto y sin
  registrar queda en manos del administrador. El administrador asigna
  dueños con `PUT /api/storage/volumes/{pool}/{name}/owner`. El primer
  arranque migra la propiedad desde los montajes de VM y registra cuántos
  volúmenes no pudo atribuir.
- **Pools de almacenamiento**: creación/edición solo `admin`.
- **Deploys de appliance**:
  - La red destino se valida contra `ListNetworks` → 400 antes de crear
    el job.
  - El payload cloud-init se valida antes de encolar.
  - Un fallo de `applyCloudInit` marca el job como `error`, **no** escribe
    `AppInfo` (la UI nunca muestra credenciales de un app sin semilla) y
    audita `appliance.deploy_cloudinit_failed`.
  - Limpieza de orfandades: `removePoolImage` en cada punto de fallo, con guardia de propiedad por inode.
- **XML**: nombres y formatos validados con regex estrictas (C-01/C-02);
  descriptores OVA con escape XML (C-03).

## 4. Qué se registra en auditoría

Log JSONL append-only en `/opt/webkvm/audit.log` (0600). Cada entrada:
`time, user, role, action, resource, ip, detail, error`.

| Acción | Ejemplo |
|---|---|
| Login/logout | `auth.login`, `auth.logout` |
| Usuarios | `user.create`, `user.update`, `user.delete` |
| Ciclo de vida VM | `vm.create`, `vm.start`, `vm.stop`, `vm.delete` |
| Cambios de sistema | `system.update`, `settings.change` |
| Appliance | `vm.appliance_deploy`, `appliance.deploy_cleanup`, `appliance.deploy_cloudinit_failed` |
| ISO | `iso.download` |
| Pools | `storage.pool.create` |

## 5. Rotación y durabilidad de auditoría

- Rotación a 10 MB con **hasta 7 backups** (`audit.log.1` … `.7`),
  límite total ≈ 80 MB.
- **fsync** tras cada `Flush` y antes del `Close` durante la rotación —
  ningún registro reconocido se pierde por buffers.
- `Logger.Close()` invocado en el apagado del servicio (flush + fsync).
- `List()` lee todos los backups (`.1`…`.7` + actual) y devuelve
  newest-first con paginado.

### Consultas útiles de auditoría

```bash
AUDIT=/opt/webkvm/audit.log

# Últimos eventos
tail -20 "$AUDIT" | jq -r '.time + " " + .user + " " + .action'

# Inicios de sesión fallidos
grep '"action":"auth.login"' "$AUDIT" | jq -r 'select(.error) | .time + " " + .ip'

# Cambios de usuarios
grep -E '"action":"user\.' "$AUDIT" | jq -r '.time + " " + .user + " " + .action + " " + (.resource // "")'

# Ciclo de vida de un VM concreto
grep '"resource":"<vm-id-or-name>"' "$AUDIT" | jq -r '.time + " " + .action'

# Deploys de appliance y sus resultados
grep -E '"action":"(vm.appliance_deploy|appliance.deploy_cleanup|appliance.deploy_cloudinit_failed)"' \
  "$AUDIT" | jq -r '.time + " " + .action + " " + (.detail.error // .error // "")'
```

> Si `jq` no está instalado, `grep '"action":"..."' "$AUDIT"` también es
> legible (una línea JSON por evento).

## 6. Jobs en segundo plano

- Descargas ISO y deploys de appliance se registran como jobs en memoria.
- **Sweeper**: goroutine con ticker de 5 min purga jobs **terminales**
  (`completed`/`error`) con más de **24 h** de antigüedad. Los jobs
  `queued`/`running` **nunca** se purgan.
- Contienda resuelta con `sync.RWMutex`; `UpdatedAt` (unix) se renueva en
  cada creación/actualización.

## 7. Checklist de auditoría (mensual)

- [ ] Revisar logins fallidos y rate-limit trips.
- [ ] Revisar cambios de roles/usuarios.
- [ ] Verificar rotación: `ls -la /opt/webkvm/audit.log*`.
- [ ] Confirmar que no hay jobs `error` acumulados en la UI de ISO.
- [ ] Confirmar backups del datadir recientes.
- [ ] Revisar deploys de appliance fallidos y su limpieza.

## 8. Incidentes de seguridad

1. **Revoca el acceso**: cambia la contraseña admin, revoca API tokens,
   rota `JWT_SECRET` (al rotar, todos los tokens de sesión se invalidan).
2. **Extrae la auditoría** antes de borrar nada.
3. **Aísla** el host (firewall/red) si sospechas compromiso del host.
4. Consulta [DISASTER-RECOVERY.es.md](DISASTER-RECOVERY.es.md) para restaurar.

## 9. Guardas fail-closed y endurecimiento de entradas

- **Guardas de disco fail-closed**: `WipeHostDisk` /
  `InitHostDiskDirectory` rechazan con `503` cuando la sonda de
  seguridad `lsblk` no puede ejecutarse o parsearse (una sonda fallida
  jamás debe leerse como "nada montado"). Un `wipefs` fallido aborta
  la vía de formateo en vez de continuar hacia `sgdisk`/`mkfs`.
- **Saneado de `mount_point`**: los montajes persistentes solo pueden
  vivir bajo `/mnt/` y `/srv/` (sin `..`, sin caracteres de
  control/salto de línea, nunca la raíz), ya que el valor se escribe
  literal en la unit systemd `.mount`.
- **Tickets de terminal con alcance**: `?ticket=` solo se acepta en
  `/api/host/terminal`, `/api/events` y `/api/vms/{id}/serial`; en
  cualquier otro sitio devuelve `403`. La PTY del host sigue exigiendo
  `/bin/login` — no hay fallback a shell root — y revalida el rol
  admin del ticket.
- **Superficie de inyección XML**: `SetBootDevice` solo acepta
  `disk`/`cdrom`/`network` (el mismo conjunto que `UpdateDomain`);
  `ImportDomain` valida el `<name>` del archivo contra el patrón de
  nombres de volumen antes de llegar a la reescritura de la ruta NVRAM.
- **Applies de firewall serializados** con fichero temporal único por
  apply; `flushTable` solo ignora "tabla inexistente" y eleva errores
  de permisos/binario.
- **Política de adjuntado de discos**: una imagen puede estar adjunta
  como máximo a una VM (`409`), y una imagen no vacía exige
  `force: true` explícito (`409` en caso contrario) — exigido en
  `CreateDisk`, no solo en la UI.
- **Cobertura de ACL de pools**: subida/descarga de ISOs, listados de
  volúmenes e ISOs y la lista global de snapshots están limitados a
  `AllowedPools` / ACLs de VM; `requirePermission` deniega cuando el
  user store no está disponible en vez de permitir.
## 10. AppArmor y aislamiento de snapshots

En Debian/Ubuntu, el perfil AppArmor generado por libvirt marca el fichero base
de un snapshot externo como solo lectura y añade una regla explícita
`deny ... w`. El block-commit offline para borrar o revertir ese snapshot falla
por tanto con `EACCES`, sin registro. WebKVM desactiva **solo la etiqueta
AppArmor** de los dominios que define cuando AppArmor está activo; QEMU sigue
siendo el usuario sin privilegios `libvirt-qemu` con DAC, seccomp y cgroups.
SELinux nunca se desactiva.

Define `WEBKVM_DISABLE_APPARMOR=0` para mantener la etiqueta y aceptar que esas
operaciones de snapshot puedan fallar hasta que libvirt publique la corrección.
Los dominios existentes se migran en el siguiente arranque, revert o borrado de
snapshot. Ver [SECURITY.es.md](../../SECURITY.es.md), sección 7.
