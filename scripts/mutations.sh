#!/usr/bin/env bash
# Tests de mutation à la main : on casse exprès une règle, et au moins un test doit échouer. Une mutation
# qui « survit » montre un test qui manque. Même méthode que le dépôt sonde, en parallèle.
# Chaque mutation travaille sur sa propre COPIE du code : les fichiers du dépôt ne sont jamais modifiés.
# Lancer depuis la racine du dépôt :  bash scripts/go.sh bash scripts/mutations.sh [V0.3]
# Avec un nom de version, seules ses mutations tournent.
# Chaque mutation compile, change un résultat, et son motif n'apparaît qu'une fois dans le fichier.
# Le code de sortie est le nombre de mutations qui survivent ou ne compilent pas.
set -u
seule=${1:-} partie="" numero=0
dossier=$(mktemp -d) || exit 1

# une NOM FICHIER ANCIEN NOUVEAU PAQUET COPIE : applique la mutation dans sa copie, et écrit le verdict.
une() {
  mkdir "$6" && cp -r go.mod ./*.go exemples internal "$6" && cd "$6" || return
  n=$(grep -cF -- "$3" "$2")
  if [ "$n" != "1" ]; then echo "MOTIF INTROUVABLE ($n fois) : $1"; return; fi
  # Remplacement littéral, sans regex : les motifs passent par l'environnement (awk -v interpréterait les \).
  cp "$2" "$6.orig"
  A="$3" B="$4" awk '{ a = ENVIRON["A"]; b = ENVIRON["B"]; i = index($0, a); if (i) $0 = substr($0, 1, i-1) b substr($0, i+length(a)); print }' "$6.orig" > "$2"
  if cmp -s "$2" "$6.orig"; then echo "PAS APPLIQUÉE : $1"; return; fi
  # Une mutation qui ne compile pas ne prouve rien : signalée, pas comptée comme détectée.
  if ! go test -count=1 -run '^$' "$5" >/dev/null 2>&1; then echo "NE COMPILE PAS : $1"
  # -timeout : une mutation peut créer une boucle sans fin. Le test échoue alors, donc elle est détectée.
  elif go test -count=1 -timeout 30s "$5" >/dev/null 2>&1; then echo "SURVIT     : $1"
  else echo "DÉTECTÉE   : $1"; fi
}

# muter NOM FICHIER ANCIEN NOUVEAU PAQUET : en arrière-plan, six à la fois.
muter() {
  if [ -n "$seule" ] && [ "$seule" != "$partie" ]; then return; fi
  while [ "$(jobs -rp | wc -l)" -ge 6 ]; do wait -n; done
  numero=$((numero + 1))
  ( une "$@" "$dossier/$numero" ) > "$dossier/$numero.verdict" 2>&1 &
}

# ---------- V0.0 : lire et écrire un message ----------
partie=V0.0
M=./internal/message/
F=internal/message/nom.go
muter "pointeur vers lui-même accepté" $F 'if cible >= limite {' 'if cible > limite {' $M
muter "nom de 256 octets accepté" $F 'if taille+1+longueur > maxNom {' 'if taille+longueur > maxNom {' $M
muter "majuscules distinguées" $F 'return len(n) == len(autre) && n.Cle() == autre.Cle()' 'return n == autre' $M
muter "octet spécial affiché tel quel" $F 'if lettreOuChiffre(c) || c == '"'-'"' || c == '"'_'"' {' 'if true {' $M
F=internal/message/message.go
muter "octets en trop acceptés" $F 'if position != len(paquet) {' 'if position > len(paquet) {' $M
muter "A de 3 octets accepté" $F 'case t == TypeA && fin-debut != 4,' 'case t == TypeA && fin-debut > 4,' $M
muter "compression oubliée" $F 'dejaEcrits[n] = len(paquet)' '_ = len(paquet)' $M
F=internal/message/edns.go
muter "taille EDNS sous 512 crue" $F 'return max(int(e.Classe), 512), true' 'return int(e.Classe), true' $M

wait
cat "$dossier"/*.verdict
problemes=$(cat "$dossier"/*.verdict | grep -vc '^DÉTECTÉE')
echo "Mutations à revoir : $problemes"
exit "$problemes"
