#!/usr/bin/env bash
# Tous les contrôles d'avant un push, les mêmes que la CI : format, go vet, tests avec -race, Semgrep, Gitleaks.
# Lancer depuis la racine du dépôt :  bash scripts/verifier.sh
# Tout tourne en parallèle, dans des images épinglées. Le code de sortie est le nombre de contrôles qui échouent.
set -u
cd "$(dirname "$0")/.." || exit 1
tmp=$(mktemp -d) || exit 1

# -race a besoin de cgo et d'un compilateur C : l'image Debian complète, pas celle de go.sh en CGO_ENABLED=0.
GO="golang:1.27.5-trixie@sha256:9e90ede802d84ae4c908cea5ebd9751386bd5c925d94e51c45b38844341e4e50"

go() { docker run --rm -v "$PWD":/src:ro -w /src -v racine-gomod:/go/pkg/mod -v racine-gocache:/root/.cache/go-build "$GO" "$@"; }
semgrep() {
  docker run --rm -v "$PWD:/src:ro" semgrep/semgrep:1.187.0@sha256:0c8dfa7aa1ca8c50233ec9110e8cd88d139dedd603d56507493f74c6f4b3e062 \
    semgrep scan --config p/default --metrics=off --error /src
}
gitleaks() {
  docker run --rm -v "$PWD:/repo:ro" ghcr.io/gitleaks/gitleaks:v8.30.1@sha256:c00b6bd0aeb3071cbcb79009cb16a60dd9e0a7c60e2be9ab65d25e6bc8abbb7f \
    "$1" /repo --no-banner --redact
}

# lancer NOM COMMANDE… : en arrière-plan, sortie gardée dans un fichier.
noms=() pids=()
lancer() { noms+=("$1"); "${@:2}" >"$tmp/$1" 2>&1 & pids+=($!); }
lancer format go sh -c 'test -z "$(gofmt -l . | tee /dev/stderr)"'
lancer vet go go vet ./...
lancer tests go go test -race -count=1 ./...
lancer semgrep semgrep
lancer gitleaks-historique gitleaks git
lancer gitleaks-fichiers gitleaks dir

echecs=0
for i in "${!pids[@]}"; do
  if wait "${pids[$i]}"; then
    echo "OK     ${noms[$i]}"
  else
    echo "ÉCHEC  ${noms[$i]}"; cat "$tmp/${noms[$i]}"; echecs=$((echecs + 1))
  fi
done
exit "$echecs"
