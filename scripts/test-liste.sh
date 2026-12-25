#!/usr/bin/env bash
# Tests de mettre-a-jour-liste.sh avec de fausses listes locales (file://) : rien n'est téléchargé.
# Lancer :  bash scripts/test-liste.sh     Le code de sortie est le nombre d'échecs.
# Le dossier temporaire (quelques octets) est laissé dans /tmp, que le système vide au redémarrage.
set -u
cd "$(dirname "$0")/.." || exit 1
tmp=$(mktemp -d) || exit 1
export LISTES_URL="file://$tmp" LISTES_MINIMUM=3
echecs=0
verifier() { if [ "$2" = "$3" ]; then echo "OK     $1"; else echo "ÉCHEC  $1 : « $2 », attendu « $3 »"; echecs=$((echecs + 1)); fi; }
maj() { if bash scripts/mettre-a-jour-liste.sh "$tmp/listes" >/dev/null 2>&1; then echo acceptée; else echo refusée; fi; }
empreinte() { sha256sum <"$tmp/listes/refuses.txt"; }

printf '# pro\na.test\nb.test\nc.test\n' >"$tmp/pro-onlydomains.txt"
printf 'd.test\ne.test\nf.test\n' >"$tmp/tif-onlydomains.txt"
verifier "bonnes listes" "$(maj)" acceptée
verifier "six domaines réunis" "$(grep -c '^[a-f]' "$tmp/listes/refuses.txt")" 6
avant=$(empreinte)
for cas in "vide:" "trop courte:a.test" "page d'erreur:<html>\n<body>\n429: Too Many Requests\n</body>\n" "à moitié folle:a.test\nb.test\nc.test\n???\n"; do
  printf '%b' "${cas#*:}" >"$tmp/tif-onlydomains.txt"
  verifier "liste ${cas%%:*}" "$(maj)" refusée
  verifier "liste ${cas%%:*} : l'ancienne reste" "$(empreinte)" "$avant"
done
mv "$tmp/tif-onlydomains.txt" "$tmp/ailleurs.txt"
verifier "liste introuvable" "$(maj)" refusée
verifier "liste introuvable : l'ancienne reste" "$(empreinte)" "$avant"
echo "$echecs échec(s)."
exit "$echecs"
