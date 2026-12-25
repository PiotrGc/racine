// racine : un résolveur DNS filtrant, écrit à la main pour comprendre ce qui se passe entre un nom et une adresse.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/PiotrGc/racine/internal/message"
)

// version est affichée par « racine -version ». Elle suit les versions du plan (V0.1 → 0.1.0).
const version = "0.0.0"

func main() {
	afficherVersion := flag.Bool("version", false, "affiche la version et quitte")
	fichier := flag.String("lire", "", "affiche en clair un message DNS enregistré dans un fichier")
	flag.Parse()
	switch {
	case *afficherVersion:
		fmt.Println("racine", version)
	case *fichier != "":
		if err := lireFichier(os.Stdout, *fichier); err != nil {
			quitter(1, err)
		}
	default:
		quitter(2, errors.New("rien à faire ; essayer -lire exemples/reponse.bin ou -version"))
	}
}

// lireFichier affiche un message DNS. Un message fait 65 535 octets au plus : la suite d'un fichier plus gros n'est pas
// lue, et rend le message invalide.
func lireFichier(sortie io.Writer, chemin string) error {
	f, err := os.Open(chemin)
	if err != nil {
		return err
	}
	defer f.Close()
	paquet, err := io.ReadAll(io.LimitReader(f, 65536))
	if err != nil {
		return err
	}
	m, err := message.Lire(paquet)
	if err != nil {
		return fmt.Errorf("%s : %w", chemin, err)
	}
	fmt.Fprint(sortie, m)
	return nil
}

// quitter écrit l'erreur et arrête racine avec ce code (2 : mauvaises options, 1 : le reste).
func quitter(code int, err error) {
	fmt.Fprintln(os.Stderr, "racine :", err)
	os.Exit(code)
}
