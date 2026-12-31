#!/usr/bin/env bash
# Test de chiffres.sh : un Prometheus jetable reçoit des mesures inventées, dont les bonnes réponses sont connues, avec un
# redémarrage au milieu (compteurs remis à zéro). Rien du homelab n'est lu.
# Lancer :  bash scripts/test-chiffres.sh     Le code de sortie est le nombre d'échecs.
set -u
cd "$(dirname "$0")/.." || exit 1
image=prom/prometheus:v3.16.0@sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06 # celle de test-image.sh
nom=essai-chiffres-$$
trap 'docker rm -f "$nom" >/dev/null 2>&1' EXIT
echecs=0
verifier() { if [ "$2" = "$3" ]; then echo "OK     $1"; else echo "ÉCHEC  $1 : « $2 », attendu « $3 »"; echecs=$((echecs + 1)); fi; }

# Deux heures de mesures, une toutes les 15 s, finies il y a 3 heures. Chaque compteur monte pendant une heure, repart de
# zéro, et remonte autant. Par heure : 600 questions, dont 360 du cache, 120 bloquées, 108 cherchées et 12 échecs.
# Les recherches : 54 en 10 à 25 ms, 54 en 25 à 50 ms. Médiane : 25 ms ; 9 sur 10 : 25 + 25 × 0,8 = 45 ms.
fin=$(($(date +%s) / 60 * 60 - 3 * 3600)) && debut=$((fin - 7215)) # 2 fois 241 relevés
mesures() {
  awk -v d="$debut" '
    function serie(nom, parheure,   i) {
      for (i = 0; i <= 481; i++) printf "%s %g %d\n", nom, parheure * (i <= 240 ? i : i - 241) / 240, d + 15 * i
    }
    BEGIN {
      print "# TYPE racine_info gauge"
      for (i = 0; i <= 481; i++) printf "racine_info{version=\"%s\"} 1 %d\n", (i <= 240 ? "a" : "b"), d + 15 * i
      print "# TYPE racine_questions counter"
      split("cache 360 bloquee 120 resolue 108 echec 12 reservee 0", q, " ")
      for (k = 1; k < 10; k += 2) serie("racine_questions_total{resultat=\"" q[k] "\"}", q[k + 1])
      print "# TYPE racine_recherche_seconds histogram"
      split("0.01 0 0.025 54 0.05 108 +Inf 108", s, " ")
      for (k = 1; k < 8; k += 2) serie("racine_recherche_seconds_bucket{le=\"" s[k] "\"}", s[k + 1])
      print "# EOF"
    }'
}
docker run -d --name "$nom" --network none --entrypoint sh "$image" -c '
  until [ -e /tmp/pret ]; do sleep 0.1; done
  promtool tsdb create-blocks-from openmetrics /tmp/mesures /prometheus &&
  exec prometheus --config.file=/etc/prometheus/prometheus.yml --storage.tsdb.path=/prometheus' >/dev/null || exit 1
mesures | docker exec -i "$nom" sh -c 'cat >/tmp/mesures && touch /tmp/pret'
for _ in $(seq 100); do docker exec "$nom" wget -qO- http://127.0.0.1:9090/-/ready >/dev/null 2>&1 && break; sleep 0.2; done

chiffres() { PROMETHEUS=$nom RACINE=$nom bash scripts/chiffres.sh "@$1" "@$2" 2>/dev/null; }
sortie=$(chiffres "$((debut - 1))" "$fin")
ligne() { echo "$sortie" | sed -n "s/^| $1 | \(.*\) |$/\1/p"; }
verifier "le redémarrage ne perd et n'invente aucune question" "$(ligne 'Questions reçues')" 1200
verifier "temps mesuré, deux versions additionnées" "$(ligne 'Temps mesuré (PC allumé)')" "2,0 h"
verifier "part du cache" "$(ligne 'Servies par le cache')" "60,0 %"
verifier "part bloquée" "$(ligne 'Bloquées')" "20,0 %"
verifier "part cherchée" "$(ligne 'Cherchées depuis la racine')" "18,0 %"
verifier "durée médiane" "$(ligne 'Durée médiane d’une recherche')" "environ 25 ms"
verifier "9 recherches sur 10" "$(ligne '9 recherches sur 10 en moins de')" "environ 45 ms"
verifier "échecs" "$(ligne 'Échecs')" "24 (2,0 %)"
verifier "mémoire lue, avec son maximum" "$(ligne Mémoire | grep -cE '^[1-9][0-9]* Mo, [1-9][0-9]* au plus fort$')" 1
verifier "période sans mesure : refusée, pas de faux zéros" "$(chiffres "$((debut - 7200))" "$((debut - 3600))"; echo "code $?")" "code 1"
verifier "fin avant le début : refusée" "$(chiffres "$fin" "$debut"; echo "code $?")" "code 2"
echo "$echecs échec(s)."
exit "$echecs"
