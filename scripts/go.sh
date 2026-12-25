#!/usr/bin/env bash
# Lance une commande Go dans l'image officielle épinglée : Go n'est pas installé sur l'hôte.
# Exemples : bash scripts/go.sh go test ./...    bash scripts/go.sh go build -o racine .
# Docker est rootless : root dans le conteneur = mon compte sur l'hôte, donc les fichiers créés m'appartiennent
# (jamais de « -u $(id -u) », qui donnerait un UID que mon compte ne possède pas).
set -euo pipefail

# Go 1.27.5, épinglé par digest : la même image à chaque fois, même si l'étiquette est déplacée.
IMAGE="golang@sha256:69a66737734b5ce5a8fd0d5f4a6f2cfa052d4c5771d9617947b0603680551deb"

# Deux volumes nommés gardent les modules téléchargés et le cache de compilation d'un lancement à l'autre.
# CGO_ENABLED=0 : un binaire statique, qui tourne sur Arch sans aucune bibliothèque C ni Go installé.
exec docker run --rm \
	-v "$PWD":/src -w /src \
	-v racine-gomod:/go/pkg/mod \
	-v racine-gocache:/root/.cache/go-build \
	-e CGO_ENABLED=0 \
	"$IMAGE" "$@"
