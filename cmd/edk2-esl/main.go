package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/moeryomenko/k8labs/internal/firmware"
)

func main() {
	cert := flag.String("certificate", "", "certificate PEM or DER")
	output := flag.String("output", "", "signature list")
	header := flag.String("header-out", "", "optional C header")

	flag.Parse()

	if *cert == "" || *output == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "--certificate and --output are required")
		os.Exit(2)
	}

	if err := generate(*cert, *output, *header); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func generate(cert, output, header string) error {
	raw, err := firmware.ReadCertificate(cert)
	if err != nil {
		return err
	}

	blob, err := firmware.SignatureList([][]byte{raw})
	if err != nil {
		return err
	}

	if err := os.WriteFile(output, blob, 0o600); err != nil {
		return err
	}

	fmt.Println("wrote", output)

	if header == "" {
		return nil
	}

	text, err := firmware.Header(
		[]firmware.NamedList{
			{Name: "K8LABS_PK_ESL", Blob: blob},
			{Name: "K8LABS_KEK_ESL", Blob: blob},
			{Name: "K8LABS_DB_ESL", Blob: blob},
		},
	)
	if err != nil {
		return err
	}

	if err := os.WriteFile(header, []byte(text), 0o600); err != nil {
		return err
	}

	fmt.Println("wrote", header)

	return nil
}
