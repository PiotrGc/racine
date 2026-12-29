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

# ---------- V0.1 : transmettre ----------
partie=V0.1
M=./internal/echange/
F=internal/echange/echange.go
muter "identifiant pas vérifié" $F 'r.ID != m.ID ||' 'false ||' $M
muter "question pas comparée" $F 'return len(r.Questions) == 1 && r.Questions[0].Egale(m.Questions[0])' 'return len(r.Questions) == 1' $M
muter "réponse sans question acceptée" $F 'return r.Code == message.CodeFormat && len(r.Reponses) == 0' 'return true' $M
muter "réponse coupée gardée" $F 'if err == nil && r.Coupe {' 'if false {' $M
muter "pas de second essai sans EDNS" $F 'if err == nil && r.Code == message.CodeFormat {' 'if false {' $M
muter "TCP pas vérifié" $F 'if !correspond(r, m) {' 'if false {' $M
muter "identifiant fixe" $F 'rand.Read(id[:])' '_ = rand.Read' $M
M=./internal/serveur/
F=internal/serveur/serveur.go
muter "écoute privée sans option" $F 'ip.IsLoopback() || reseauPrive && ip.IsPrivate()' 'ip.IsLoopback() || ip.IsPrivate()' $M
muter "réponse prise pour une question" $F 'if n < 12 || err == nil && q.Reponse {' 'if n < 12 {' $M
muter "ANY accepté" $F 'return t == message.TypeANY || t == message.TypeAXFR' 'return t == message.TypeAXFR' $M
muter "autre classe acceptée" $F 'case q.Questions[0].Classe != message.ClasseIN, refuse(q.Questions[0].Type):' 'case refuse(q.Questions[0].Type):' $M
muter "gros paquet UDP pas coupé" $F 'min(taille, message.TailleUDP)' '65000 + 0*taille' $M
muter "connexions TCP sans limite" $F 'places := make(chan struct{}, maxTCP)' 'places := make(chan struct{}, 100*maxTCP)' $M
M=.
F=service.go
muter "noms réservés envoyés dehors" $F 'if zonesReservees[n] {' 'if false {' $M
muter "majuscules contournent les noms réservés" $F 'for n := q.Nom.Cle(); n != message.Racine' 'for n := q.Nom; n != message.Racine' $M
muter "un seul essai" $F 'if err == nil || ctx.Err() != nil {' 'if true {' $M

# ---------- V0.2 : le cache ----------
partie=V0.2
M=./internal/cache/
F=internal/cache/cache.go
muter "expiration ignorée" $F 'if !maintenant.Before(e.finit) {' 'if false {' $M
muter "TTL pas décompté" $F 'e.TTL -= min(passe, e.TTL)' 'e.TTL -= 0 * passe' $M
muter "TTL le plus long gardé" $F 'd = min(d, time.Duration(e.TTL)*time.Second)' 'd = max(d%dureeMax, time.Duration(e.TTL)*time.Second)' $M
muter "mémoire sans limite" $F 'for c.octets > c.maxOctets {' 'for false {' $M
muter "la plus récente part en premier" $F 'c.oublier(c.ordre.Back())' 'c.oublier(c.ordre.Front())' $M
muter "ordre d'usage ignoré" $F 'c.ordre.MoveToFront(element)' '_ = element' $M
muter "recherche liée au premier client" $F 'context.WithoutCancel(ctx), k' 'ctx, k' $M
muter "demandes pas groupées" $F 'c.enCours[k] = enCours' '_ = enCours' $M
muter "panne pas gardée" $F 'c.garder(k, &message.Message{Code: message.CodeEchec})' '_ = k' $M
muter "minimum du SOA ignoré" $F 'min(minimum, e.TTL)' 'min(minimum*0+e.TTL, e.TTL)' $M
muter "majuscules : autre entrée" $F 'k := cle{q.Nom.Cle(), q.Type}' 'k := cle{q.Nom, q.Type}' $M

# ---------- V0.3 : le blocage ----------
partie=V0.3
M=./internal/message/
F=internal/message/nom.go
muter "chaîne de pointeurs sans limite" $F 'sauts > maxSauts {' 'false {' $M
M=./internal/blocage/
F=internal/blocage/blocage.go
muter "sous-domaines pas bloqués" $F 'n != message.Racine; n = n.Parent()' 'n != message.Racine; n = message.Racine' $M
muter "exceptions ignorées" $F 'return dedans(c.refuses, n) && !dedans(c.exceptions, n)' 'return dedans(c.refuses, n)' $M
muter "liste vide acceptée" $F 'if len(refuses.empreintes) == 0 {' 'if false {' $M
muter "liste abîmée acceptée" $F 'case invalides*100 > lignes:' 'case false:' $M
muter "liste énorme acceptée" $F 'case limite.N <= 0 ||' 'case' $M
muter "com accepté" $F 'n.Etiquettes() < 2' 'n.Etiquettes() < 1' $M
muter "majuscules de la liste gardées" $F 'string(n.Cle())))' 'string(n)))' $M
muter "tableau pas trié" $F 'slices.Sort(e.empreintes)' '_ = slices.Sort[[]uint64]' $M
muter "rechargement oublié" $F 'if err := l.Recharger(); err != nil {' 'if err := error(nil); err != nil {' $M
muter "fichier relu sans changement" $F 'if etat == vu {' 'if etat == vu && false {' $M
M=./internal/serveur/
muter "toutes les questions recopiées" internal/serveur/serveur.go 'if len(q.Questions) == 1 { //' 'if true { //' $M
M=.
F=service.go
muter "CNAME vers un domaine bloqué accepté" $F 'case s.detourne(q, r):' 'case false:' $M
muter "exception ignorée pour un CNAME" $F 'if s.liste == nil || s.liste.Autorise(q.Nom) {' 'if s.liste == nil {' $M
muter "domaine bloqué demandé dehors" $F 'if s.liste != nil && s.liste.Bloque(q.Nom) {' 'if false {' $M

# ---------- V0.4 : depuis la racine ----------
partie=V0.4
M=./internal/resolution/
F=internal/resolution/resolution.go
muter "réponse sans autorité crue" $F 'case m.Autorite && voulus != nil:' 'case voulus != nil:' $M
muter "délégation vers la même zone suivie" $F '|| e.Nom.Egal(z.nom) ||' '|| false ||' $M
muter "délégation vers une autre branche suivie" $F '!q.Nom.Dans(e.Nom) {' 'false {' $M
muter "CNAME pas suivi" $F 'if len(r.Reponses) == 0 || r.Reponses[0].Type == q.Type {' 'if true {' $M
muter "délégations pas retenues" $F 'r.zones[z.nom] = z' '_ = z' $M
muter "serveur sans adresse ignoré" $F 'sous.sans = append(sous.sans, serveur)' '_ = serveur' $M
muter "serveur suivant pas essayé" $F 'err == nil || ctx.Err() != nil {' 'true {' $M
muter "REFUSED pris pour une réponse" $F 'if m.Code != message.CodeOK && m.Code != message.CodeInconnu {' 'if false {' $M
muter "SOA oublié" $F 'negative.Autorites = []message.Enregistrement{e}' '_ = e' $M

# ---------- V0.5 : se défendre ----------
partie=V0.5
muter "glue hors zone crue" $F '|| !serveur.Dans(z.nom) {' '{' $M
muter "autres noms acceptés dans la réponse" $F '|| !e.Nom.Egal(q.Nom):' '|| false:' $M
muter "tous les serveurs sans adresse cherchés" $F 'z.sans[:min(len(z.sans), maxSans)]' 'z.sans' $M
muter "serveurs introuvables recherchés encore" $F 'if e.introuvables[cle] {' 'if false {' $M
muter "recherches de serveurs sans limite totale" $F 'e.resteSans < 0 {' 'false {' $M
muter "budget sans limite" $F 'if e.reste--; e.reste < 0 {' 'if e.reste--; false {' $M
muter "nom entier montré à tous" $F 'envoi, entier := q, raccourcies >= maxMinimise ||' 'envoi, entier := q, true ||' $M
muter "pas de repli sur le nom entier" $F 'case err == nil && z.nom.Etiquettes() < 2:' 'case err == nil:' $M
muter "repli même sous la racine" $F 'case err == nil && z.nom.Etiquettes() < 2:' 'case false:' $M
muter "adresses locales interrogées" $F 'if !e.r.locales && !publique(a) ||' 'if' $M
muter "adresses de Tailscale publiques" $F 'netip.MustParsePrefix("100.64.0.0/10")' 'netip.MustParsePrefix("100.64.0.0/16")' $M

# ---------- V0.6 : métriques et journal ----------
partie=V0.6
M=.
F=journal.go
muter "journal sans limite" $F 'j.taille+int64(len(texte)) > j.maxOctets {' 'false {' $M
muter "taille d'un journal repris oubliée" $F 'j.f, j.taille = f, info.Size()' 'j.f, j.taille = f, 0*info.Size()' $M
muter "journal lisible par tous" $F '0o600' '0o644' $M
muter "ligne perdue pas comptée" $F 'if err != nil { // disque plein' 'if false { // disque plein' $M
F=metriques.go
muter "cache compté dans les durées" $F 'if r != resolue {' 'if false {' $M
muter "paniers pas cumulés" $F 'cumul += c.paniers[i]' 'cumul = c.paniers[i]' $M
muter "refus de liste compté réussi" $F 'c.recharges[reussi]++' 'c.recharges[true || reussi]++' $M
F=service.go
muter "réponse du cache comptée résolue" $F 'case garde:' 'case garde && false:' $M
muter "échec compté résolu" $F 'Code: message.CodeEchec}, enEchec' 'Code: message.CodeEchec}, resolue' $M

# ---------- V0.10 : le journal borné en jours ----------
partie=V0.10
M=.
F=journal.go
muter "journal pas tourné à la moitié" $F 'depasse(j.chemin, duree/2)' 'depasse(j.chemin, duree)' $M
muter "vieux fichier gardé" $F 'return os.Remove(j.chemin + ".1")' 'return nil' $M
muter "vieux fichier effacé trop tôt" $F 'j.chemin+".1", duree-controle)' 'j.chemin+".1", duree/2)' $M
muter "ligne gardée jusqu'au contrôle suivant" $F 'duree-controle)' 'duree)' $M
muter "ligne du futur gardée" $F '|| premiere.Sub(maintenant) > time.Hour' '' $M
muter "ligne coupée pas terminée" $F "fin[0] != '\n' {" 'false {' $M
muter "tube accepté comme journal" $F 'if !info.Mode().IsRegular() {' 'if false {' $M
muter "fichier en panne jamais rouvert" $F 'j.f = nil // rouvert' '// rouvert' $M
muter "recherches sans limite" internal/cache/cache.go 'if len(c.enCours) >= maxRecherches {' 'if false {' ./internal/cache/
muter "cache bloqué par les recherches" internal/serveur/serveur.go 'maxEnCours   = 2048' 'maxEnCours   = 512' $M
muter "première ligne abîmée : gardée" $F 'return time.Time{}, true' 'return time.Time{}, false' $M
muter "durée pas vérifiée" main.go 'o.journalJours < 1 || o.journalJours > 365' 'o.journalJours < 0' $M

# ---------- V0.11 : les serveurs en IPv6 ----------
partie=V0.11
M=./internal/resolution/
F=internal/resolution/resolution.go
muter "IPv6 essayée même sans route" $F 'a.Is6() && e.sansIPv6 {' 'false {' $M
muter "IPv6 avant l'IPv4" $F 'return x.BitLen() - y.BitLen()' 'return y.BitLen() - x.BitLen()' $M
muter "glue IPv6 oubliée" $F 'ipv6 = append(ipv6, a)' '_ = append(ipv6, a)' $M
muter "adresse IPv6 pas cherchée" $F '[]message.Type{message.TypeA, message.TypeAAAA}' '[]message.Type{message.TypeA}' $M
muter "tout bloc IPv6 accepté" $F '!ipv6Publiques.Contains(a) ||' '' $M
muter "Teredo accepté" $F 'netip.MustParsePrefix("2001::/23")' 'netip.MustParsePrefix("2001:0:1::/48")' $M
muter "seul Teredo refusé" $F 'netip.MustParsePrefix("2001::/23")' 'netip.MustParsePrefix("2001::/32")' $M
muter "réseau de la machine oublié" $F 'return ok && reseau.Contains(a.AsSlice())' 'return ok && reseau == nil' $M
muter "toute erreur prise pour une absence de route" $F 'op.Op == "dial" && op.Net == "udp"' 'op.Net == "udp"' $M

wait
cat "$dossier"/*.verdict
problemes=$(cat "$dossier"/*.verdict | grep -vc '^DÉTECTÉE')
echo "Mutations à revoir : $problemes"
exit "$problemes"
