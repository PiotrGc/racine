#!/usr/bin/env bash
# Tests de l'image Docker de racine : elle est petite et durcie, elle répond aux questions, bloque, compte, écrit son
# journal et s'arrête proprement. Sans Internet : le conteneur n'a aucun réseau, et un second racine joue l'extérieur.
# Lancé par la CI après la construction de l'image, et à la main sous Linux avec Docker :
#   docker build -t racine:test . && bash scripts/test-image.sh racine:test
# Chaque test affiche OK ou ÉCHEC. Le code de sortie est le nombre d'échecs : 0 veut dire que tout passe.
set -u
cd "$(dirname "$0")/.." || exit 1

image=${1:-racine:test}
# nslookup, wget et promtool, pour interroger racine. Épinglée par digest, comme dans le homelab.
outils=prom/prometheus:v3.16.0@sha256:e04987641b57704f408e31f6373ba4138ecf27cb4a165d24aabb6c38fddd0f06
nom=test-racine
echecs=0

# verifier NOM CODE : affiche le résultat d'un test (CODE = le $? du test, 0 = réussi) et compte les échecs.
# Attention : aucun $(…) dans les arguments, il remettrait $? à 0 avant qu'on le lise.
verifier() {
  if [ "$2" = "0" ]; then echo "OK     $1"; else echo "ÉCHEC  $1"; echecs=$((echecs + 1)); fi
}
nettoyer() { docker rm -f "$nom" "$nom-dehors" >/dev/null 2>&1; }
trap nettoyer EXIT
nettoyer
tmp=$(mktemp -d) || exit 1 # quelques Ko, laissés dans /tmp
mkdir "$tmp/listes" "$tmp/journal" && chmod 755 "$tmp" "$tmp/listes" && chmod 777 "$tmp/journal" # écrit par nobody
echo "pub.example" >"$tmp/listes/refuses.txt"

dedans() { docker run --rm --network "container:$nom" --entrypoint "$1" "$outils" "${@:2}" 2>&1; }
demander() { dedans nslookup -port="${2:-5300}" -type=a "$1" 127.0.0.1; }
page() { dedans wget -qO- http://127.0.0.1:9153/metrics; }

taille=$(docker image inspect --format '{{.Size}}' "$image")
[ "$taille" -lt 15000000 ]
verifier "image de moins de 15 Mo ($((taille / 1000000)) Mo)" $?
utilisateur=$(docker image inspect --format '{{.Config.User}}' "$image")
[ "$utilisateur" = "65534:65534" ]
verifier "utilisateur de l'image : 65534:65534 (trouvé : $utilisateur)" $?
[ "$(docker run --rm --network none "$image")" = "$(sed -n 's/^const version = "\(.*\)"$/racine \1/p' main.go)" ]
verifier "sans option, elle donne la version de main.go" $?
sortie=$(docker run --rm --network none "$image" -ecouter 0.0.0.0:5300 -reseau-prive -mode resoudre 2>&1)
[ $? = 2 ] && grep -q "refusée" <<<"$sortie"
verifier "écouter partout (0.0.0.0) est refusé, même avec -reseau-prive" $?

# Le racine testé transmet au second, qui partage son réseau et répond en 5301 : il n'a pas d'Internet, donc SERVFAIL.
docker run -d --name "$nom" --network none --read-only --cap-drop ALL --security-opt no-new-privileges --memory 128m \
  -v "$tmp/listes:/listes:ro" -v "$tmp/journal:/journal" "$image" -ecouter 127.0.0.1:5300 -amont 127.0.0.1:5301 \
  -bloquer /listes/refuses.txt -metriques 127.0.0.1:9153 -journal /journal/racine.log >/dev/null
docker run -d --name "$nom-dehors" --network "container:$nom" --read-only --cap-drop ALL "$image" \
  -ecouter 127.0.0.1:5301 -mode resoudre >/dev/null
sleep 1

demander app.localhost | grep -q "127.0.0.1$"
verifier "localhost répond 127.0.0.1" $?
demander a.pub.example | grep -q "NXDOMAIN"
verifier "un sous-domaine de la liste est bloqué" $?
demander example.org | grep -q "SERVFAIL"
verifier "sans Internet, la réponse est SERVFAIL, pas le silence" $?

page >"$tmp/page"
grep -qE '^racine_questions_total\{resultat="bloquee"\} [1-9]' "$tmp/page" && grep -qE '^racine_questions_total\{resultat="echec"\} [1-9]' "$tmp/page" \
  && grep -qxF 'racine_liste_domaines 1' "$tmp/page"
verifier "les questions sont comptées" $?
docker run --rm -i --network none --entrypoint promtool "$outils" check metrics <"$tmp/page" >/dev/null 2>&1
verifier "promtool check metrics : page valide" $?

# Le journal est en 0600, à « nobody » : lu depuis un conteneur du même compte.
docker run --rm --network none -u 65534:65534 -v "$tmp/journal:/journal:ro" --entrypoint cat "$outils" /journal/racine.log >"$tmp/lignes"
grep -q '"nom":"a.pub.example.","type":"A","code":"NXDOMAIN","resultat":"bloquee"' "$tmp/lignes"
verifier "le blocage est dans le journal" $?

printf 'pub.example\nautre.example\n' >"$tmp/listes/neuve" && mv "$tmp/listes/neuve" "$tmp/listes/refuses.txt"
for _ in $(seq 15); do sleep 1; page >"$tmp/page"; grep -qxF 'racine_liste_domaines 2' "$tmp/page" && break; done
grep -qxF 'racine_liste_domaines 2' "$tmp/page" && demander autre.example | grep -q "NXDOMAIN"
verifier "la liste remplacée est rechargée sans redémarrer" $?

debut=$(date +%s%N)
docker stop "$nom" >/dev/null
duree_ms=$((($(date +%s%N) - debut) / 1000000))
[ "$(docker inspect --format '{{.State.ExitCode}}' "$nom")" = 0 ] && [ "$duree_ms" -lt 5000 ]
verifier "docker stop : arrêt propre, en ${duree_ms} ms" $?

echo
echo "$echecs échec(s)."
exit "$echecs"
