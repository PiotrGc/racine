# racine

Un résolveur DNS filtrant en Go, écrit à la main (bibliothèque standard seulement, aucun paquet DNS) pour comprendre ce qui se passe entre un nom et une adresse. En cours : voir les branches `v0.x`.

V0.0 : lire et écrire un message DNS, noms compressés compris.

```sh
bash scripts/go.sh go build -o racine .   # Go tourne dans une image épinglée, rien à installer
./racine -lire exemples/reponse.bin       # affiche un message DNS enregistré
bash scripts/verifier.sh                  # format, go vet, tests -race, Semgrep, Gitleaks
bash scripts/go.sh bash scripts/mutations.sh
```
