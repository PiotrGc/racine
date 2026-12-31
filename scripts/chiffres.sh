#!/usr/bin/env bash
# Les chiffres du README, calculés depuis Prometheus, qui lit la page /metrics de racine toutes les 15 secondes.
# Lancer :  bash scripts/chiffres.sh [DÉBUT] [FIN]      par défaut, du branchement du PC (27/12/2026 à 15 h 36) à maintenant
#           bash scripts/chiffres.sh "2026-12-29 15:10" "2026-12-29 18:15"
# Écrit un tableau Markdown, à coller dans le README. Des nombres seulement : /metrics ne contient aucun nom de domaine.
# Lecture seule : des questions à Prometheus et à Docker, rien d'autre. Ni le journal ni le port DNS ne sont touchés.
# shortcut: Prometheus garde 15 jours dans le homelab ; plus tard, le début manque sans que rien ne le dise.
set -u
export LC_ALL=C # des points dans les nombres, que le tri et awk comprennent
PROMETHEUS=${PROMETHEUS:-homelab-prometheus-1} # les conteneurs : test-chiffres.sh donne les siens
RACINE=${RACINE:-homelab-racine-1}

debut=$(date -d "${1:-2026-12-27 15:36}" +%s) && fin=$(date -d "${2:-now}" +%s) || exit 2
[ "$fin" -gt "$debut" ] || { echo "La fin doit venir après le début." >&2; exit 2; }
F="[$((fin - debut))s]"

# valeur REQUÊTE : le nombre rendu par Prometheus. Pas de réponse, ou NaN (0 divisé par 0) : on s'arrête, plutôt que
# d'écrire un faux zéro dans le README.
valeur() {
  local v
  v=$(docker exec "$PROMETHEUS" promtool query instant --time="$fin" http://127.0.0.1:9090 "$1" | sed -n 's/^.* => \([^ ]*\) @.*/\1/p')
  case $v in "" | NaN | *[!0-9.e+-]*) echo "Pas de mesure pour : $1" >&2; return 1 ;; esac
  echo "$v"
}

# increase() additionne les hausses : quand un redémarrage remet le compteur à zéro, il repart de là. Seules manquent les
# questions des 15 dernières secondes avant chaque arrêt.
total=$(valeur "sum(increase(racine_questions_total$F))") || exit 1
awk "BEGIN { exit !($total >= 1) }" || { echo "Aucune question dans cette période." >&2; exit 1; }
part() { valeur "sum(increase(racine_questions_total{resultat=\"$1\"}$F))"; }
duree() { valeur "1000 * histogram_quantile($1, sum by (le) (increase(racine_recherche_seconds_bucket$F)))"; }
cache=$(part cache) && bloquee=$(part bloquee) && resolue=$(part resolue) && echec=$(part echec) &&
  mediane=$(duree 0.5) && neuf=$(duree 0.9) &&
  heures=$(valeur "sum(count_over_time(racine_info$F)) * 15 / 3600") || exit 1

# La mémoire n'est pas dans /metrics : Docker la donne pour maintenant, le noyau garde le maximum depuis le démarrage du
# conteneur. Ce maximum compte aussi le cache de fichiers, que le noyau reprend quand il veut.
memoire=$(docker stats --no-stream --format '{{.MemUsage}}' "$RACINE" | cut -d/ -f1) && [ -n "$memoire" ] || exit 1
id=$(docker inspect -f '{{.Id}}' "$RACINE") || exit 1
pic=$(find /sys/fs/cgroup -path "*$id*" -name memory.peak -exec cat {} + 2>/dev/null | sort -n | tail -1)

awk -v t="$total" -v c="$cache" -v b="$bloquee" -v r="$resolue" -v e="$echec" -v m="$mediane" -v n="$neuf" -v h="$heures" \
  -v mem="$memoire" -v pic="${pic:-0}" -v debut="$(date -d "@$debut" +%d/%m/%Y)" -v fin="$(date -d "@$fin" +%d/%m/%Y)" '
  function pc(x) { return virgule(sprintf("%.1f", 100 * x / t)) " %" }
  function virgule(x) { sub(/\./, ",", x); return x }
  BEGIN {
    printf "| Du %s au %s | |\n|---|---|\n", debut, fin
    printf "| Temps mesuré (PC allumé) | %s h |\n", virgule(sprintf("%.1f", h))
    printf "| Questions reçues | %d |\n", t + .5
    printf "| Servies par le cache | %s |\n", pc(c)
    printf "| Bloquées | %s |\n", pc(b)
    printf "| Cherchées depuis la racine | %s |\n", pc(r)
    printf "| Durée médiane d’une recherche | environ %.0f ms |\n", m
    printf "| 9 recherches sur 10 en moins de | environ %.0f ms |\n", n
    printf "| Échecs | %d (%s) |\n", e + .5, pc(e)
    sub(/MiB */, "", mem)
    printf "| Mémoire | %.0f Mo", mem
    if (pic > 0) printf ", %.0f au plus fort", pic / 1048576
    print " |"
  }'
