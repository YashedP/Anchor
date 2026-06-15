package main

import (
	"golang.org/x/tools/go/analysis/singlechecker"

	"github.com/YashedP/go-boilerplate/internal/tools/consumeriface"
)

func main() {
	singlechecker.Main(consumeriface.Analyzer)
}
