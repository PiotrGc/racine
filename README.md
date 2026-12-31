# racine

[![ci](https://github.com/PiotrGc/racine/actions/workflows/ci.yml/badge.svg)](https://github.com/PiotrGc/racine/actions/workflows/ci.yml)

**Un résolveur DNS filtrant, écrit en Go à partir de zéro.** Il trouve l'adresse d'un nom en partant des serveurs racine d'Internet, sans passer par le DNS d'un fournisseur ou de Google. Il garde les réponses en cache et bloque les domaines publicitaires et malveillants. Mon PC s'en sert depuis le 27 décembre 2026.

Tout est écrit avec la bibliothèque standard, sans aucun paquet DNS : lecture et écriture des messages, cache, blocage, résolution. Le but est de comprendre ce qui se passe entre un nom et une adresse, et ce qu'un attaquant peut y faire.

## Comment ça marche

```mermaid
flowchart TD
    PC[Mon PC] -->|question| L{Dans la liste<br>de blocage ?}
    L -->|oui| B[« ce nom n'existe pas »]
    L -->|non| C{Dans le cache ?}
    C -->|oui| R[réponse immédiate]
    C -->|non| S[Serveurs racine] -->|« voir org. »| T[Serveurs de org.]
    T -->|« voir example.org. »| D[Serveurs de example.org.] -->|adresse| R
```

La même chose en vrai, avec `racine -trace example.org` :

```
zone                     serveur         question → réponse
.                        192.33.4.12     org. A → voir org. (12 adresses, 0 serveurs sans adresse) (4 ms)
org.                     199.249.120.1   example.org. A → voir example.org. (0 adresses, 2 serveurs sans adresse) (4 ms)
.                        199.7.91.13     com. A → voir com. (26 adresses, 0 serveurs sans adresse) (4 ms)
com.                     192.48.79.30    cloudflare.com. A → voir cloudflare.com. (20 adresses, 0 serveurs sans adresse) (12 ms)
cloudflare.com.          162.159.5.6     ns.cloudflare.com. A → A 173.245.58.100 (5 ms)
cloudflare.com.          162.159.2.9     mitch.ns.cloudflare.com. A → A 108.162.193.208 (4 ms)
example.org.             108.162.193.208 example.org. A → A 104.20.26.136 (6 ms)
```

- **Lignes 1 et 2 :** la racine ne reçoit que `org.`, jamais le nom entier. Chaque serveur n'apprend que ce qu'il lui faut.
- **Lignes 3 à 6 :** `org.` nomme les serveurs de `example.org.` sans donner leur adresse. Il faut donc d'abord résoudre le nom d'un de ces serveurs, en repartant de la racine.
- **Ligne 7 :** le bon serveur répond enfin.

## En chiffres

<!-- CHIFFRES : le 3 janvier 2027, remplacer ce tableau par la sortie de « bash scripts/chiffres.sh ». -->
| Du 27/12/2026 au **[À MESURER]** | |
|---|---|
| Temps mesuré (PC allumé) | **[À MESURER]** |
| Questions reçues | **[À MESURER]** |
| Servies par le cache | **[À MESURER]** |
| Bloquées | **[À MESURER]** |
| Cherchées depuis la racine | **[À MESURER]** |
| Durée médiane d’une recherche | **[À MESURER]** |
| 9 recherches sur 10 en moins de | **[À MESURER]** |
| Échecs | **[À MESURER]** |
| Mémoire | **[À MESURER]** |

Usage réel d'un seul PC, calculé par [`scripts/chiffres.sh`](scripts/chiffres.sh) depuis Prometheus. Les durées sont celles des recherches faites dehors, estimées à partir d'un histogramme ; le cache n'y est pas compté. La liste contient environ un million de domaines, à 8 octets chacun.

## Les défenses

Chaque paquet reçu est considéré comme hostile, qu'il vienne d'un client ou d'un serveur.

| Attaque | Réponse de racine |
|---|---|
| **Fausse réponse** glissée avant la vraie (RFC 5452) | Port source et identifiant imprévisibles à chaque requête, question comparée. Un paquet qui ne correspond pas est ignoré, sans arrêter l'attente. |
| **Serveur menteur**, qui parle d'une zone qui n'est pas la sienne | Un serveur n'est cru que sur sa zone, adresses de serveurs comprises. Chaque CNAME est revérifié chez celui qui en a le droit. |
| **Amplification** : une question qui en déclenche des centaines (NXNS) | 60 requêtes et 12 secondes au plus par question, trois serveurs sans adresse cherchés par délégation. |
| **Accès au réseau local** par une adresse piégée | Une adresse privée ou réservée donnée par un serveur d'Internet n'est jamais interrogée, en IPv4 comme en IPv6. |
| **Paquet malformé** | Longueurs vérifiées, pointeurs de compression sans boucle, lecture testée par fuzzing. |
| **Résolveur ouvert**, utilisé pour attaquer d'autres gens | Écoute sur la machine elle-même, ou sur une IP privée avec `-reseau-prive`. `0.0.0.0` est toujours refusé. |
| **Curiosité** des serveurs interrogés | Chacun ne voit que la partie utile du nom (RFC 9156). Les noms locaux (`.lan`, `.local`, inverses d'IP privées) ne sortent jamais. |

## Les limites

- **Pas de DNSSEC :** une réponse n'est pas vérifiée par signature. Les défenses rendent une fausse réponse difficile à glisser, pas impossible.
- **Les requêtes sortent en clair**, comme pour tout résolveur qui interroge directement les serveurs. Le fournisseur d'accès peut les lire.
- **Un filtre DNS se contourne :** une app qui utilise son propre DNS chiffré, ou une adresse IP directe, passe à côté.
- **IPv6 en secours seulement :** les serveurs sont joints en IPv4 d'abord, et les serveurs racine uniquement en IPv4. Dans un conteneur qui a une route IPv6, racine ne reconnaît pas les adresses IPv6 publiques des appareils de la maison.
- **Un seul utilisateur :** racine sert un PC. Il n'a pas été essayé avec le trafic d'une entreprise.

## Les contrôles

Tests avec détection d'accès concurrents (`-race`), fuzzing, Semgrep et Gitleaks. **101 mutations** cassent exprès une règle du code, chacune doit faire échouer un test. Aucun test n'utilise Internet : de faux serveurs DNS locaux jouent la racine et les autres.

```sh
bash scripts/verifier.sh                           # format, go vet, tests -race, Semgrep, Gitleaks
bash scripts/go.sh bash scripts/mutations.sh       # tests de mutation
bash scripts/test-liste.sh                         # mise à jour de la liste
bash scripts/test-chiffres.sh                      # calcul des chiffres ci-dessus
bash scripts/test-image.sh                         # l'image Docker
```

## Mode d'emploi

### Essayer

```sh
docker run --rm ghcr.io/piotrgc/racine:v1.0.0 -trace example.org
```

Ou depuis les sources, sans installer Go :

```sh
bash scripts/go.sh go build -o racine .            # Go tourne dans une image épinglée
./racine -ecouter 127.0.0.1:5300 -mode resoudre    # cherche depuis la racine
./racine -ecouter 127.0.0.1:5300 -amont 1.1.1.1:53 # ou transmet à un résolveur choisi
./racine -lire exemples/reponse.bin                # affiche un message DNS enregistré
dig @127.0.0.1 -p 5300 example.org
```

Les réponses sont gardées en mémoire le temps de leur durée de vie (`-cache 32`, en Mo), y compris « ce nom n'existe pas ». Les demandes identiques arrivées en même temps ne font partir qu'une requête.

### Bloquer

```sh
bash scripts/mettre-a-jour-liste.sh                # télécharge les listes de hagezi dans listes/ (jamais dans le dépôt)
./racine -ecouter 127.0.0.1:5300 -mode resoudre -bloquer listes/refuses.txt -autoriser listes/exceptions.txt
```

Un domaine de la liste et tous ses sous-domaines répondent « n'existe pas », comme un nom dont le CNAME mène à un domaine bloqué. Le fichier d'exceptions, facultatif, passe avant. Les fichiers sont relus dès qu'ils changent ; une liste vide, énorme ou abîmée est refusée et l'ancienne reste. Chaque domaine ne prend que 8 octets en mémoire.

### Voir ce qui se passe

`-metriques 127.0.0.1:9153` sert `/metrics` pour Prometheus : `racine_questions_total{resultat=…}` (`cache`, `resolue`, `bloquee`, `reservee`, `echec`), `racine_recherche_seconds` (histogramme des recherches dehors), `racine_cache_entrees`, `racine_cache_octets`, `racine_liste_domaines`, `racine_liste_rechargements_total{resultat=…}`, `racine_journal_lignes_perdues_total`. Aucun nom de domaine n'y figure.

`-journal racine.log` écrit une ligne JSON par question. Ce doit être un vrai fichier, pas `/dev/stdout`. Au-delà de `-journal-mo` (10 Mo), le fichier est renommé en `.1` et un neuf commence. **Aucune ligne ne reste plus de `-journal-jours` (7 jours)** : le journal tourne aussi à la moitié de cette durée, et `.1` est effacé quand sa plus vieille ligne l'atteint. Il reste donc toujours entre 3,5 et 7 jours. C'est un historique de navigation : droits `0600`, jamais dans le dépôt.

```json
{"ts":"2026-12-25T12:00:00.123Z","client":"127.0.0.1","nom":"example.org.","type":"A","code":"NOERROR","resultat":"resolue","duree_ms":31.2,"reponses":2}
```

### Docker

L'image `ghcr.io/piotrgc/racine` ne contient que le binaire (moins de 15 Mo), sans droits (`65534:65534`).

Dans un conteneur, racine écoute sur l'IP privée du conteneur (`-reseau-prive`), jamais sur `0.0.0.0` : il lui faut une IP fixe dans le réseau du compose, et un port publié sur `127.0.0.1` seulement. Le système de fichiers peut être en lecture seule, sauf le dossier du journal.
