# BORRADOR (no publicar): notas de la versión correctiva de HA

Estado: borrador local. Nada de esto está publicado. Push y tag requieren autorización explícita del dueño.

## Qué corrige esta versión

- Fencing opt-in en el setup: por defecto `stonith-enabled=false`. SBD (fencing por watchdog) solo se configura si se pide explícitamente. Los clusters existentes NO cambian.

- Identidad pcsd: un nodo sin identidad aprobada no puede recibir una colocación nueva de carga (API de movimiento, respuesta 409 `pcsd_pin_missing`). La identidad aprobada es la que se confirma con la huella leída en el propio nodo.
- Alta de nodos: sigue requiriendo identidad aprobada (`pcsd_pin_missing`).
- Preflight: comprobación de alcance TCP 2224 de cada nodo planificado, autorresolución de nombres y aviso de corosync por defecto.

## Qué NO corrige (lectura obligatoria)

- Las versiones públicas v0.1.15, v0.1.15-fix01, v0.1.16 y v0.1.16-fix01 usan identidad TOFU (confianza en el primer contacto). Esta versión no cambia la configuración de los clusters ya existentes.
- El fencing NO está validado. Las pruebas del lab (un único host Proxmox, dos nodos de prueba) no reproducen un fallo real de red entre nodos.
- `stonith-enabled=true` estaba activo en los clusters creados con estas versiones (SBD sobre softdog por defecto). Sin un agente de fencing validado, un fallo puede dejar recursos sin recuperar o, en el peor caso, arrancar una VM en dos nodos.
- La retirada de nodos (`cluster_remove.go`, evacuación con `pcs node standby`) NO pasa por la comprobación de identidad: Pacemaker elige el destino de cada recurso. Es una excepción documentada. Revisión obligatoria antes de la siguiente versión; la ruta definitiva es enrutarla por la misma guarda, con tests. No debe quedar como excepción permanente.

## Pasos para operadores de clusters existentes

Comprobar en cada cluster, solo de lectura:

    pcs property config | grep stonith
    pcs stonith status
    stonith_admin -L

Si `stonith-enabled=true` y no hay un dispositivo de fencing validado en su entorno, decidir con su responsable de infraestructura si se mantiene el failover automático. Desactivar stonith también tiene riesgos (sin fencing no hay recuperación automática segura): es una decisión operativa, no una recomendación automática.

## Recomendación

No usar HA automática en producción hasta que el fencing se haya probado en hardware independiente (dos hosts físicos con IPMI o PDU, cortando la red de un nodo, con el dispositivo de fencing fuera del nodo caído).

## Pendiente de decisión del dueño

- Valor por defecto de `stonith-enabled` para clusters nuevos: decidido (fencing opt-in, commit a1f73b2). Pendiente de autorizar: publicación.
- Enrutar la retirada de nodos por la guarda de identidad (C4): documentado, pendiente.
- Autorizar push y tag.
