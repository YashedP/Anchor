// Command accesstokenkey generates an access-token signing key as PKCS #8 PEM,
// or derives the PKIX public key that keeps a retired key verifying tokens.
//
//	go run ./cmd/accesstokenkey [-alg ML-DSA-44|ES256|RS256] [-single-line]
//	go run ./cmd/accesstokenkey -public < signing-key.pem
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/YashedP/go-boilerplate/internal/authtoken"
)

// maxKeyInputBytes bounds stdin; an RSA-4096 PKCS #8 PEM is about 3.3 KB.
const maxKeyInputBytes = 64 << 10

var errKeyInputTooLarge = errors.New("key input is too large")

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "accesstokenkey:", err)
		os.Exit(1)
	}
}

func run(args []string, stdin io.Reader, stdout io.Writer) error {
	flags := flag.NewFlagSet("accesstokenkey", flag.ContinueOnError)
	algorithmName := flags.String("alg", string(authtoken.AlgorithmMLDSA44), "signing algorithm: ML-DSA-44, ES256, or RS256")
	singleLine := flags.Bool("single-line", false, `print the PEM on one line with literal \n separators for env files`)
	public := flags.Bool("public", false, "read a private key PEM from stdin and print its public key PEM")

	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}

	var (
		encoded []byte
		err     error
	)

	if *public {
		encoded, err = publicKeyPEM(stdin)
	} else {
		encoded, err = privateKeyPEM(*algorithmName)
	}

	if err != nil {
		return err
	}

	output := string(encoded)
	if *singleLine {
		output = strings.ReplaceAll(strings.TrimSpace(output), "\n", `\n`) + "\n"
	}

	if _, err := io.WriteString(stdout, output); err != nil {
		return fmt.Errorf("write key: %w", err)
	}

	return nil
}

func privateKeyPEM(algorithmName string) ([]byte, error) {
	algorithm, err := authtoken.ParseAlgorithm(algorithmName)
	if err != nil {
		return nil, fmt.Errorf("select algorithm: %w", err)
	}

	key, err := authtoken.GenerateKey(algorithm)
	if err != nil {
		return nil, fmt.Errorf("generate key: %w", err)
	}

	encoded, err := authtoken.MarshalPrivateKeyPEM(key)
	if err != nil {
		return nil, fmt.Errorf("encode key: %w", err)
	}

	return encoded, nil
}

func publicKeyPEM(stdin io.Reader) ([]byte, error) {
	input, err := io.ReadAll(io.LimitReader(stdin, maxKeyInputBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read private key: %w", err)
	}

	if len(input) > maxKeyInputBytes {
		return nil, errKeyInputTooLarge
	}

	key, err := authtoken.ParsePrivateKeyPEM(input)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}

	encoded, err := authtoken.MarshalPublicKeyPEM(key.Public())
	if err != nil {
		return nil, fmt.Errorf("encode public key: %w", err)
	}

	return encoded, nil
}
