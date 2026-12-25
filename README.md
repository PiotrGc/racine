# racine

Un résolveur DNS filtrant en Go, écrit à la main (bibliothèque standard seulement, aucun paquet DNS) pour comprendre ce qui se passe entre un nom et une adresse. En cours : une branche par version.

```sh
bash scripts/go.sh go build -o racine .            # Go tourne dans une image épinglée, rien à installer
./racine -lire exemples/reponse.bin                # affiche un message DNS enregistré
./racine -ecouter 127.0.0.1:5300 -amont 1.1.1.1:53 # répond en transmettant à un résolveur choisi
dig @127.0.0.1 -p 5300 example.org
```

Les réponses sont gardées en mémoire le temps de leur durée de vie (`-cache 32`, en Mo), y compris « ce nom n'existe pas ». Les demandes identiques arrivées en même temps ne font partir qu'une requête.

## Bloquer

```sh
bash scripts/mettre-a-jour-liste.sh                # télécharge les listes de hagezi dans listes/ (jamais dans le dépôt)
./racine -ecouter 127.0.0.1:5300 -amont 1.1.1.1:53 -bloquer listes/refuses.txt -autoriser listes/exceptions.txt
```

Un domaine de la liste et tous ses sous-domaines répondent « n'existe pas », comme un nom dont le CNAME mène à un domaine bloqué. Le fichier d'exceptions, facultatif, passe avant. Les fichiers sont relus dès qu'ils changent ; une liste vide, énorme ou abîmée est refusée et l'ancienne reste. Chaque domaine ne prend que 8 octets en mémoire.

## Depuis la racine

```sh
./racine -ecouter 127.0.0.1:5300 -mode resoudre    # plus aucun résolveur extérieur
./racine -trace www.wikipedia.org                  # montre chaque serveur interrogé
```

```
zone                     serveur         question → réponse
.                        199.7.91.13     www.wikipedia.org. A → voir org. (6 adresses, 0 serveurs sans adresse) (4 ms)
org.                     199.19.53.1     www.wikipedia.org. A → voir wikipedia.org. (3 adresses, 0 serveurs sans adresse) (21 ms)
wikipedia.org.           198.35.27.27    www.wikipedia.org. A → CNAME dyna.wikimedia.org. (11 ms)
```

## Limites


racine n'écoute que sur la machine elle-même, ou sur une IP privée avec `-reseau-prive` : un résolveur ouvert à Internet sert à attaquer d'autres gens.

Contrôles : `bash scripts/verifier.sh` (format, go vet, tests `-race`, Semgrep, Gitleaks) et `bash scripts/go.sh bash scripts/mutations.sh`.
