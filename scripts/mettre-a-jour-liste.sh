#!/usr/bin/env bash
# Télécharge les listes de blocage de hagezi (GPL-3.0) sur cette machine, et les réunit dans un seul fichier. Elles ne
# vont jamais dans le dépôt (.gitignore). racine voit le fichier changer et le recharge sans s'arrêter.
#   bash scripts/mettre-a-jour-liste.sh [DOSSIER]     (par défaut : listes/)
# Une liste vide, trop courte, énorme ou abîmée est refusée : l'ancien fichier reste en place, et le code de sortie est 1.
# Les fichiers de travail (*.neuf) restent dans le dossier et sont écrasés la fois suivante : rien n'est jamais supprimé.
set -euo pipefail
dossier=${1:-$(dirname "$0")/../listes}
# pro : publicité et pistage ; tif : domaines malveillants.
base=${LISTES_URL:-https://raw.githubusercontent.com/hagezi/dns-blocklists/main/wildcard}
minimum=${LISTES_MINIMUM:-50000} # domaines par liste ; les vraies en ont plusieurs centaines de milliers
mkdir -p "$dossier"

for liste in pro tif; do
  : >"$dossier/$liste.neuf" # une liste vide à distance ne laisse pas celle de la dernière fois
  curl --fail --silent --show-error --location --max-time 120 --max-filesize 60000000 \
    --output "$dossier/$liste.neuf" "$base/$liste-onlydomains.txt"
  # Compte les domaines, et les lignes qui n'en sont pas.
  LC_ALL=C awk -v minimum="$minimum" -v liste="$liste" '
    /^[ \t\r]*(#|$)/ { next }
    /^[A-Za-z0-9_.-]+\r?$/ && /\./ { bons++; next }
    { fous++ }
    END {
      printf "%s : %d domaines, %d lignes illisibles\n", liste, bons, fous
      if (bons < minimum || fous * 100 > bons) { print "liste refusée, l\047ancienne reste"; exit 1 }
    }' "$dossier/$liste.neuf"
done

cat "$dossier/pro.neuf" "$dossier/tif.neuf" >"$dossier/refuses.neuf"
chmod 644 "$dossier/refuses.neuf" # lu par « nobody » dans le conteneur
mv "$dossier/refuses.neuf" "$dossier/refuses.txt" # même disque : le remplacement est instantané
echo "écrite : $dossier/refuses.txt"
