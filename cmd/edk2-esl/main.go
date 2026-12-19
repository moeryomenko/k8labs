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
	raw, err := firmware.ReadCertificate(*cert)
	var blob []byte
	if err == nil {
		blob, err = firmware.SignatureList([][]byte{raw})
	}
	if err == nil {
		err = os.WriteFile(*output, blob, 0o600)
	}
	if err == nil {
		fmt.Println("wrote", *output)
	}
	if err == nil && *header != "" {
		var text string
		text, err = firmware.Header(
			[]firmware.NamedList{
				{Name: "K8LABS_PK_ESL", Blob: blob},
				{Name: "K8LABS_KEK_ESL", Blob: blob},
				{Name: "K8LABS_DB_ESL", Blob: blob},
			},
		)
		if err == nil {
			err = os.WriteFile(*header, []byte(text), 0o600)
		}
		if err == nil {
			fmt.Println("wrote", *header)
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
