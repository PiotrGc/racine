// Tests du blocage : sous-domaines, exceptions, listes refusées, rechargement. Et la mémoire, avec une vraie liste.
package blocage

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/PiotrGc/racine/internal/fauxdns"
)

// ecrire crée un fichier de liste dans le dossier du test.
func ecrire(t testing.TB, chemin, texte string) {
	t.Helper()
	if err := os.WriteFile(chemin, []byte(texte), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestBloque(t *testing.T) {
	dossier := t.TempDir()
	refuses, exceptions := filepath.Join(dossier, "refuses"), filepath.Join(dossier, "exceptions")
	ecrire(t, refuses, "# en-tête\npub.test\n\nTraceur.Exemple.test # commentaire\r\n")
	ecrire(t, exceptions, "utile.pub.test\n")
	l, err := Charger(refuses, exceptions)
	if err != nil {
		t.Fatal(err)
	}
	for nom, attendu := range map[string]bool{
		"pub.test": true, "a.pub.test": true, "b.a.PUB.test": true, "traceur.exemple.test": true,
		"monpub.test": false, "exemple.test": false, "test": false, "pub.test.org": false, ".": false,
		"utile.pub.test": false, "x.utile.pub.test": false, "inutile.pub.test": true,
	} {
		if l.Bloque(fauxdns.Nom(nom)) != attendu {
			t.Errorf("%s : attendu bloqué = %v", nom, attendu)
		}
	}
	if !l.Autorise(fauxdns.Nom("x.utile.pub.test")) || l.Autorise(fauxdns.Nom("pub.test")) {
		t.Error("Autorise")
	}
	if l.Taille() != 2 {
		t.Errorf("%d domaines", l.Taille())
	}
}

func TestListesRefusees(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "liste")
	ecrire(t, chemin, "pub.test\n")
	l, err := Charger(chemin, "")
	if err != nil {
		t.Fatal(err)
	}
	for quoi, texte := range map[string]string{
		"vide":                 "",
		"que des remarques":    "# rien\n",
		"page d'erreur":        "<html>\n<body>429: Too Many Requests</body>\n</html>\n",
		"domaine com":          "com\n",
		"ligne interminable":   strings.Repeat("a", 100_000),
		"2 % de lignes folles": strings.Repeat("a.test\n", 98) + "???\n???\n",
	} {
		ecrire(t, chemin, texte)
		if err := l.Recharger(); err == nil {
			t.Errorf("%s : acceptée", quoi)
		}
		if !l.Bloque(fauxdns.Nom("pub.test")) {
			t.Fatalf("%s : l'ancienne liste est perdue", quoi)
		}
	}
	ecrire(t, chemin, strings.Repeat("a.test\n", 199)+"???\n")
	if err := l.Recharger(); err != nil || l.Taille() != 1 {
		t.Errorf("une ligne illisible sur 200 ne doit pas refuser la liste : %v", err)
	}
	if _, err := Charger(chemin+"-absent", ""); err == nil {
		t.Error("fichier absent accepté")
	}
}

// remarques est un fichier sans fin, fait de lignes de 127 « # » : énorme, sans l'écrire sur le disque.
type remarques struct{ position int }

func (r *remarques) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = '#'
		if r.position++; r.position%128 == 0 {
			p[i] = '\n'
		}
	}
	return len(p), nil
}

func TestListeEnorme(t *testing.T) {
	if _, err := lire(&remarques{}); err == nil {
		t.Error("liste sans fin acceptée")
	}
}

// TestBeaucoup : 500 domaines, tous retrouvés. Avec deux ou trois, un tableau mal trié passerait inaperçu.
func TestBeaucoup(t *testing.T) {
	var texte strings.Builder
	for i := range 500 {
		fmt.Fprintf(&texte, "d%d.test\n", i)
	}
	e, err := lire(strings.NewReader(texte.String()))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 500 {
		if nom := fmt.Sprintf("d%d.test", i); !dedans(e, fauxdns.Nom(nom)) {
			t.Fatalf("%s introuvable", nom)
		}
	}
}

// TestSurveiller : synctest fait passer le temps instantanément.
func TestSurveiller(t *testing.T) {
	chemin := filepath.Join(t.TempDir(), "liste")
	ecrire(t, chemin, "pub.test\n")
	synctest.Test(t, func(t *testing.T) {
		l, err := Charger(chemin, "")
		if err != nil {
			t.Fatal(err)
		}
		var notes []string
		go l.Surveiller(t.Context(), 10*time.Second, func(note string, _ bool) { notes = append(notes, note) })
		synctest.Wait()
		attendre := func() { time.Sleep(11 * time.Second); synctest.Wait() }
		attendre()
		if len(notes) != 0 {
			t.Fatalf("rien n'a changé : %q", notes)
		}
		ecrire(t, chemin, "autre.test\nencore.test\n")
		attendre()
		if len(notes) != 1 || !l.Bloque(fauxdns.Nom("autre.test")) || l.Bloque(fauxdns.Nom("pub.test")) {
			t.Fatalf("liste pas rechargée : %q", notes)
		}
		ecrire(t, chemin, "")
		attendre()
		attendre()
		if len(notes) != 2 || !strings.Contains(notes[1], "l'ancienne reste") || !l.Bloque(fauxdns.Nom("autre.test")) {
			t.Fatalf("liste vide : %q", notes)
		}
	})
}

// TestVraieListe mesure la mémoire avec la liste téléchargée par scripts/mettre-a-jour-liste.sh. Sautée sans elle.
func TestVraieListe(t *testing.T) {
	const chemin = "../../listes/refuses.txt"
	if _, err := os.Stat(chemin); err != nil {
		t.Skip("pas de liste sur cette machine")
	}
	memoire := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	avant, debut := memoire(), time.Now()
	l, err := Charger(chemin, "")
	if err != nil {
		t.Fatal(err)
	}
	duree := time.Since(debut)
	octets := memoire() - avant
	t.Logf("%d domaines, %d Ko en mémoire, chargés en %v", l.Taille(), octets/1024, duree.Round(time.Millisecond))
	if octets > uint64(l.Taille())*9 {
		t.Errorf("%d octets pour %d domaines", octets, l.Taille())
	}
	runtime.KeepAlive(l)
}
