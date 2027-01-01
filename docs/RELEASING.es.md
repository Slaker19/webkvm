# PUBLICAR WebKVM

[**English**](RELEASING.md) • [**Español**](RELEASING.es.md)

Checklist para mantenedores. El objetivo actual es **`v0.1.28`**; los workflows
de release y Docker se disparan con tags `v*`.

> Los comandos de abajo son documentación. No ejecutes el commit, el tag ni el
> push hasta que la release esté revisada y aprobada.

## 1. Comprobaciones previas

Antes de cada versión, compara los dos digest de los índices multiplataforma del Dockerfile con Docker Hub (Node y Ubuntu). Actualiza ambas etapas de Ubuntu juntas. Contrasta los SHA-256 de Go para linux-amd64 y linux-arm64 con go.dev/dl. Ejecuta `npm audit`, `go mod verify`, `govulncheck` sobre el código y los dos binarios, y `bash packaging/zimaos/test-incus-bootstrap.sh`. Construye con `--pull --no-cache` para renovar también los paquetes APT.

Desde un checkout limpio:

```bash
cd backend
go test -race ./...
go run github.com/golangci/golangci-lint/cmd/golangci-lint@v1.64.6 run --timeout=5m

cd ../frontend
npm ci --ignore-scripts
npm test
npm run test:dom
npm run lint
npx prettier --check .
npm run build

cd ..
bash scripts/check-i18n.sh
bash scripts/check-undefined-components.sh
bash packaging/zimaos/test-incus-sysext.sh

# Workflows (sintaxis, expresiones, entradas de las acciones, shellcheck)
go run github.com/rhysd/actionlint/cmd/actionlint@latest
```

Esperado: lint 0, tests Go con race OK, 493 unitarios + 558 DOM de frontend,
i18n simétrico en `en/es/ca`, pruebas de integridad del sysext y build correcto.

## 2. Revisión de contenido público

El repositorio es público. Antes de preparar el índice:

```bash
git status --porcelain
git diff --check
```

- No publiques `tasks/`, `graphify-out/`, `.agents/`, `anti-slop/`, `.claude/`,
  `.opencode/`, scripts privados de laboratorio, `ROADMAP-*.md` ni `.env` locales. `.gitignore`
  ya los excluye.
- `AGENTS.md` no debe contener hostnames reales, IPs de laboratorio, rutas
  privadas ni credenciales.
- `docs/runbooks/HA-CLUSTER*` debe usar placeholders (direcciones RFC 5737 y
  `node-a/b/c`), no una topología real.
- `scripts/deploy-to-dev.sh` usa una dirección de documentación por defecto.
- `packaging/zimaos/validated/webkvm_incus.raw`, su `SHA256SUMS` y
  `webkvm-incus-notices.tar.gz` son entradas de release intencionadas,
  validadas en ZimaOS; se confirman juntas y la imagen nunca se sustituye por
  una recompilación local.
- Sin claves privadas, tokens ni contraseñas: `git grep` de `PRIVATE KEY`,
  `ghp_`, `github_pat_`, `sk-`, `AKIA`, `xox` no debe devolver nada.

## 3. Versión y changelog

Todo debe decir `0.1.28` (el tag de git conserva la `v`):

- `CHANGELOG.md` / `CHANGELOG.es.md` — sección `[0.1.28]`, fechada y con las
  novedades de la versión.
- `frontend/package.json` y `package-lock.json`.
- `packaging/arch/PKGBUILD` (`_pkgver`, URL de origen).
- Ejemplos de README/docs que muestren una versión de release.
- `[Unreleased]` no debe contener informes privados de laboratorio ni enlaces a
  scripts ignorados.

## 4. Preparar índice y commit

Revisa los ficheros nuevos de la release: paquetes/tests nuevos de backend,
componentes/tests nuevos de frontend, `docs/runbooks/`,
`scripts/install-ha-stack.sh`, `packaging/ocf/`,
`packaging/standalone/test-ha-stack.sh` y la unidad de firewall HA. Después:

```bash
git add -A
git diff --cached --check
git diff --cached --stat
```

El índice no debe contener artefactos internos ignorados. Commit de release:

```bash
if git show-ref --verify --quiet refs/tags/v0.1.28; then
  git log -1 --oneline v0.1.28
  exit 1
fi
git commit -m "chore(release): v0.1.28" || exit 1
git tag -a v0.1.28 -m "WebKVM v0.1.28" || exit 1
git push --atomic origin main refs/tags/v0.1.28
```

## 5. Release de GitHub y assets

Al empujar el tag `v0.1.28`, `.github/workflows/release.yml` genera:

- `webkvm-0.1.28-linux_amd64`
- `webkvm-cli-0.1.28-linux_amd64`
- `webkvm-0.1.28.tar.gz`
- `webkvm_0.1.28_amd64.deb`
- `webkvm-0.1.28-1.x86_64.rpm`
- `webkvm-update`
- `PKGBUILD` y `webkvm-bin.install`, con el checksum de este tarball
- `webkvm_incus.raw`, `webkvm-incus-bootstrap.sh`, `webkvm-install-incus-sysext.sh` y
  `webkvm-incus-notices.tar.gz` para Incus opcional en ZimaOS
- `webkvm-zimaos-compose.yml`
- `SHA256SUMS`

Las fechas salen del commit etiquetado, así que volver a compilarlo con las
mismas herramientas genera los mismos ficheros.

Marca la release como **latest**. El updater de la UI e `install.sh` leen
`/releases/latest`; un draft o una release antigua no se ofrecerá.

## 6. Validar la actualización desde la UI

En una instalación nativa 0.1.27:

1. Abre `/#/status` como admin; la tarjeta de actualización debe ofrecer
   `v0.1.28`.
2. Ejecuta la actualización. El modo release descarga
   `webkvm-0.1.28-linux_amd64`, verifica su entrada en `SHA256SUMS`, conserva
   `webkvm.previous`, reinicia el servicio y hace health check. El modo source
   hace pull y recompila.
3. Confirma que `webkvm version` dice `0.1.28` y que `/api/health` responde OK.
4. Arranca o borra un snapshot de una VM existente: la etiqueta AppArmor se
   añade de forma perezosa; no hay que editar el XML a mano.
5. Prueba el rollback con `webkvm.previous` (o `make rollback`) y confirma que
   arranca la versión anterior.

Las instalaciones Docker deben descargar la imagen nueva, no usar el botón.

## 7. Paquete AUR de terceros

El paquete `webkvm-bin` de AUR lo mantiene un tercero, no los
mantenedores de WebKVM. No lo publicamos y no podemos responder por él; no lo
presentes como oficial ni recomendado.

El `packaging/arch/PKGBUILD` de este repositorio es una referencia para
compilar en local con `makepkg`. Su checksum es un valor de relleno que `makepkg`
rechaza: el binario incluye su propio commit, así que el hash no puede ir en ese
mismo commit. Descarga el `PKGBUILD` y el `webkvm-bin.install` publicados con la
release, o usa `scripts/render-pkgbuild.sh` con un tarball local. Nunca compiles
con `SKIP`.

## 8. Clústeres HA

**Puerta de validación (HA):** un hito que toque rutas de código HA (drain,
evacuación, integración Pacemaker/Incus, módulo de clúster) debe publicarse con
su slice de validación en vivo en verde — las comprobaciones pertinentes de
[GUIDED-VALIDATION.md](runbooks/GUIDED-VALIDATION.es.md) ejecutadas contra el
lab de 3 nodos, con los resultados anotados en
[HA-CLUSTER.es.md](runbooks/HA-CLUSTER.es.md) citando el tag publicado (p. ej.
`v0.1.15-fix01`) y el entorno (p. ej. «3 Ubuntu VMs, Proxmox»), nunca un
«validado» a secas. Las etiquetas solo se actualizan con esa evidencia del lab;
SBD/watchdog sigue «solo simulado» hasta probarse en hardware real. Una release
cuyas features HA no tengan su slice verde no sale.

**Alertas de CodeQL (HA / seguridad):** antes de etiquetar o justo tras
ejecutarse el escaneo, revisa las alertas abiertas de CodeQL en las rutas
tocadas y descarta las excepciones intencionales cubiertas por tests dejando
justificación escrita que cite el test correspondiente (precedente: alertas
#129/#134/#136/#137).

**Gate automático:** `make release-check` (y el paso `HA evidence gate` de
`.github/workflows/release.yml`) falla cuando §10 de **ambos** runbooks HA no
tiene una entrada que cite la versión que se libera. Escribe la entrada antes de
etiquetar citando el número de versión; el tag solo la reverifica. Un paso
fallido en el workflow de release significa que el tag existe pero no se publica
ni release, ni assets, ni imagen.

El botón de la UI solo actualiza el nodo que sirve el panel. Para un clúster HA
real, sigue [HA-CLUSTER.es.md](runbooks/HA-CLUSTER.es.md#1211-actualizar-webkvm-en-un-clúster-ha):
deshabilita `webkvm-app`, actualiza todos los nodos con el mismo binario,
reactiva y verifica. El rollback se hace igual desde `webkvm.previous`.
