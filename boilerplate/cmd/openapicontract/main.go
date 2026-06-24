package main

import (
	"errors"
	"fmt"
	"os"

	"github.com/YashedP/go-boilerplate/internal/tools/openapicontract"
)

const (
	normalizeArgumentCount = 4
	verifyArgumentCount    = 8
)

var errUsage = errors.New("usage: openapicontract normalize <json> <yaml> <handler-dir> | verify <public-json> <public-yaml> <internal-json> <internal-yaml> <handler-dir> <routes.go> <bruno-dir>")

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}

	switch args[0] {
	case "normalize":
		if len(args) != normalizeArgumentCount {
			return usage()
		}

		if err := openapicontract.Normalize(args[1], args[2], args[3]); err != nil {
			return fmt.Errorf("normalize OpenAPI contract: %w", err)
		}

		return nil
	case "verify":
		if len(args) != verifyArgumentCount {
			return usage()
		}

		if err := openapicontract.Verify(args[1], args[2], args[3], args[4], args[5], args[6], args[7]); err != nil {
			return fmt.Errorf("verify OpenAPI contract: %w", err)
		}

		return nil
	default:
		return usage()
	}
}

func usage() error {
	return errUsage
}
