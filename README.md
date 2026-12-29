# racine

[![ci](https://github.com/PiotrGc/racine/actions/workflows/ci.yml/badge.svg)](https://github.com/PiotrGc/racine/actions/workflows/ci.yml)

Un résolveur DNS filtrant en Go, écrit à la main (bibliothèque standard seulement, aucun paquet DNS) pour comprendre ce qui se passe entre un nom et une adresse. Il trouve les adresses lui-même en partant des serveurs racine, garde les réponses en cache et bloque les domaines publicitaires et malveillants.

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

## Voir ce qui se passe

`-metriques 127.0.0.1:9153` sert `/metrics` pour Prometheus : `racine_questions_total{resultat=…}` (`cache`, `resolue`, `bloquee`, `reservee`, `echec`), `racine_recherche_seconds` (histogramme des recherches dehors), `racine_cache_entrees`, `racine_cache_octets`, `racine_liste_domaines`, `racine_liste_rechargements_total{resultat=…}`, `racine_journal_lignes_perdues_total`. Aucun nom de domaine n'y figure.

`-journal racine.log` écrit une ligne JSON par question. Ce doit être un vrai fichier, pas `/dev/stdout`. Au-delà de `-journal-mo` (10 Mo), le fichier est renommé en `.1` et un neuf commence. **Aucune ligne ne reste plus de `-journal-jours` (7 jours)** : le journal tourne aussi à la moitié de cette durée, et `.1` est effacé quand sa plus vieille ligne l'atteint. Il reste donc toujours entre 3,5 et 7 jours. C'est un historique de navigation : droits `0600`, jamais dans le dépôt.

```json
{"ts":"2026-12-25T12:00:00.123Z","client":"127.0.0.1","nom":"example.org.","type":"A","code":"NOERROR","resultat":"resolue","duree_ms":31.2,"reponses":2}
```

## Docker

L'image `ghcr.io/piotrgc/racine` ne contient que le binaire (moins de 15 Mo), sans droits (`65534:65534`) :

```sh
docker run --rm ghcr.io/piotrgc/racine:v0.11.0 -trace example.org
```

Dans un conteneur, racine écoute sur l'IP privée du conteneur (`-reseau-prive`), jamais sur `0.0.0.0` : il lui faut une IP fixe dans le réseau du compose, et un port publié sur `127.0.0.1` seulement. Le système de fichiers peut être en lecture seule, sauf le dossier du journal.

## Les défenses

- **Fausses réponses** (RFC 5452) : un port source et un identifiant imprévisibles par requête, la question comparée, et un paquet qui ne correspond pas est ignoré sans arrêter l'attente.
- **Serveurs menteurs** : un serveur n'est cru que sur sa zone, adresses de serveurs comprises. Chaque CNAME est revérifié chez celui qui en a le droit.
- **Travail borné** : 60 requêtes et 12 secondes au plus par question, trois serveurs sans adresse cherchés par délégation (attaque NXNS).
- **Réseau local** : une adresse privée donnée par un serveur d'Internet n'est jamais interrogée.
- **Vie privée** : chaque serveur ne voit que la partie du nom utile (RFC 9156), et les noms locaux (`.lan`, `.local`, inverses d'IP privées) ne sortent jamais.
- **Paquets hostiles** : longueurs vérifiées, pointeurs de compression sans boucle, lecture testée par fuzzing.

## Limites

Pas de DNSSEC : une réponse n'est pas vérifiée par signature. Les serveurs sont interrogés en IPv4 d'abord, puis en IPv6 si aucune adresse IPv4 ne répond ou n'existe ; il faut alors que la machine, ou le réseau du conteneur, ait de l'IPv6. Les serveurs racine le sont en IPv4 seulement. Une app qui utilise son propre DNS chiffré passe à côté du filtre.



racine n'écoute que sur la machine elle-même, ou sur une IP privée avec `-reseau-prive` : un résolveur ouvert à Internet sert à attaquer d'autres gens.

## Contrôles

`bash scripts/verifier.sh` (format, go vet, tests `-race`, Semgrep, Gitleaks) ; `bash scripts/go.sh bash scripts/mutations.sh` (tests de mutation) ; `bash scripts/test-liste.sh` ; `bash scripts/test-image.sh`. Les tests n'utilisent pas Internet : de faux serveurs DNS locaux jouent la racine et les autres.
