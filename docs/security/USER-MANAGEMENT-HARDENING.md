# Endurecimiento del manejo de usuarios — 2026-12-08

Informe de decisión y cambios. Alcance: autenticación local de WebKVM
(`users.json`, contraseñas, TOTP, códigos de respaldo). No cubre OIDC, WebAuthn
ni los tokens de API más allá de lo indicado.

## Punto de partida

La revisión encontró cuatro debilidades:

1. Los códigos de respaldo TOTP se guardaban en claro en `users.json`, y el
   secreto TOTP también.
2. Contraseñas de 8 caracteres y bcrypt con coste 10.
3. El límite de intentos era por (IP, usuario); no había señal a nivel de
   cuenta frente a un ataque distribuido.
4. Las cuentas inexistentes y las inactivas respondían en tiempos distintos
   (oráculo de enumeración).

## Consejo (cuatro voces)

| Voz | Posición |
|---|---|
| Arquitecto | Separar el problema en dos: los códigos de respaldo admiten hash; el secreto TOTP no, sin una clave que no viaje en el backup. Subir coste y mínimo con rehash transparente. |
| Escéptico | Con backups que ya incluyen `jwt.key`, cifrar solo el TOTP no protege del robo del backup: es teatro. Hashear códigos sí. Rechazar bloqueo global. |
| Pragmático | Enviar mínimo 12 + coste 12, dummy para inactivas y hash de códigos esta semana; aplazar el resto. Un bloqueo global puede dejar fuera al único admin. |
| Crítico | El rehash debe ser atómico y reverificar la contraseña, o una sesión concurrente pisa un cambio de contraseña. El dummy debe ir al coste actual o reabre el oráculo. |

**Veredicto:** se aplican las medidas que no dependen de una clave externa ni
pueden bloquear la cuenta. Se rechazan, con motivo, el cifrado del secreto TOTP
y el bloqueo global.

## Cambios aplicados

### Contraseñas

- Mínimo de 12 caracteres. Con menos de 16 se exigen 3 de 4 clases; 16 o más
  no exige mezcla. La denylist y sus variantes decoradas siguen aplicando.
- bcrypt con coste 12 para altas, cambios y reseteos.
- Rehash transparente al iniciar sesión (`UpgradePasswordHash`): relee el
  usuario bajo el lock de escritura y **reverifica la contraseña**, de modo que
  un login concurrente no sobrescribe un cambio reciente.
- Las cuentas con hash antiguo se rehashean en su primer login correcto; nadie
  es expulsado ni forzado a cambiar contraseña.

### Enumeración por tiempo

- Cuenta inexistente e inactiva: se ejecuta un bcrypt dummy al coste actual.
- Hash heredado (coste 10): se añade una comparación dummy al coste actual
  antes de la real, para que el tiempo no delate qué cuentas aún no han
  iniciado sesión desde la actualización.
- El dummy se genera al arrancar al mismo coste que los hashes nuevos; un dummy
  fijo a coste 10 habría reabierto el oráculo tras la migración.

### Códigos de respaldo TOTP

- Se guardan solo como hash bcrypt; la comparación la hace bcrypt.
- Un código se consume al usarse y no vuelve a aceptarse.
- Migración automática al cargar: un `users.json` con códigos en claro los
  hashea y reescribe el fichero una vez. Los códigos que el usuario ya anotó
  siguen funcionando.

### Lo que se rechazó y por qué

- **Cifrar el secreto TOTP sin KMS.** La clave tendría que vivir en el mismo
  data-dir que entra en el backup, junto con `jwt.key`. Quien robe el backup
  forja sesiones de admin con `jwt.key`; el TOTP cifrado no cambia ese riesgo y
  añade un modo de fallo silencioso (restaurar sin la clave rompe el 2FA).
  La solución real es cifrar el backup completo, no este campo.
- **Bloqueo global por cuenta.** En un aparato con un solo admin, cualquiera en
  la LAN puede dejarle fuera. El límite por (IP, usuario) ya acota el ataque
  online; bcrypt 12 y TOTP encarecen el resto.

## Verificación

- `go vet ./internal/user ./internal/api` limpio.
- `go test -short ./internal/user ./internal/api ./internal/auth`: verde
  (19 s / 51 s / cache).
- Tests nuevos: coste de hash, rehash transparente, no pisar una contraseña
  cambiada, códigos hasheados y de un solo uso, migración de códigos en claro,
  y que `UserResponse` no expone `password_hash`, `totp_secret`,
  `totp_backup_codes` ni `session_epoch`.
- Coste medido: 66 ms (coste 10) → 295 ms (coste 12) en el host de desarrollo,
  y 48 ms → 193 ms en el mini PC; ~4x, dentro del límite de intentos.
- Frontend: textos de política a 12 en inglés/español/catalán y `minlength=12`.

## Compatibilidad verificada

Una sesión de Agy montó una instalación simulada con un `users.json` de la
versión anterior (hash bcrypt coste 10, TOTP activo y código de respaldo en
claro) y ejecutó el binario nuevo contra ella. Resultado: **7/7 PASS**.

1. Un JWT emitido antes de la actualización (`session_epoch: 0`) sigue
   devolviendo 200: nadie pierde la sesión.
2. El login con la contraseña antigua (coste 10) funciona.
3. Tras ese login el hash pasa a `$2a$12$` y la contraseña sigue valiendo.
4. El código de respaldo antiguo se acepta una vez y el segundo intento
   devuelve 401.
5. En `users.json` los códigos ya aparecen como `$2a$12$…`.
6. `/api/users` no expone `password_hash`, `totp_secret`,
   `totp_backup_codes` ni `session_epoch`.
7. `session_epoch` sigue en 0 tras toda la migración.

Detalle observado: al hashear códigos en claro en el arranque, el coste es
~200 ms por código en este hardware; con 8 códigos son ~1,6 s, una sola vez.

## Compatibilidad con instalaciones existentes

- El esquema de `users.json` no cambia: solo el contenido de
  `totp_backup_codes` pasa de texto a hash bcrypt.
- Las sesiones abiertas siguen valiendo: la actualización no toca el
  `session_epoch`.
- Las contraseñas actuales, incluidas las de 8 caracteres, siguen funcionando.
  La política nueva solo se aplica al crear o cambiar una contraseña.
- El secreto TOTP no se toca. Los códigos de respaldo que el usuario ya tenía
  anotados siguen sirviendo: se normalizan a mayúsculas y se comparan contra el
  hash.
- Tokens de API, passkeys, OIDC y cuotas no se ven afectados.
- Al restaurar un backup antiguo se migra solo, en el primer arranque.

Notas de marcha atrás y arranque:

- Volver a una versión anterior deja los códigos de respaldo hasheados en el
  fichero; esa versión los compara en claro y dejarían de aceptarse. La
  contraseña y el TOTP normal siguen funcionando. Si se plantilla un rollback,
  hay que avisar de que los códigos de respaldo deben regenerarse.
- La primera vez que arranca con códigos en claro, hashearlos cuesta una
  fracción de segundo por código (bcrypt 12). En un equipo lento con un usuario
  y 8 códigos puede añadir varios segundos al arranque, una sola vez.

## Riesgos residuales

1. El secreto TOTP sigue en claro en `users.json`. Mitigación actual: permisos
   0600 y no exponerlo por la API. Pendiente: cifrado del backup completo.
2. Sin límite global por cuenta, un ataque distribuido contra un solo usuario
   depende del jail por IP. Recomendado activarlo en instalaciones expuestas.
3. Las cuentas con hash heredado responden más lento hasta su primer login
   (comparación doble). Delata «hash antiguo», no existencia.
4. Coste medido en el mini PC (x86): 48 ms con coste 10 y 193 ms con coste 12
   por verificación. Un alta de 2FA con 8 códigos añade ~1,5 s una vez, y la
   migración de códigos en claro al arrancar cuesta lo mismo por usuario con
   2FA. En ARM lento podría acercarse al segundo por intento; el limitador de
   5 intentos/15 min lo acota.
5. OIDC y WebAuthn no se han revisado en esta pasada.

## Siguiente paso recomendado

Cifrar el backup completo (o al menos `users.json` + `jwt.key`) con una clave
que no viaje en el propio backup, y añadir un aviso al operador cuando el jail
esté desactivado.
