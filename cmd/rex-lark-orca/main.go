package main

import (
	"os"
	"syscall"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/orcaadapter"
)

// Temporary attachment bodies are owner-only whatever the shell's umask.
func main() {
	syscall.Umask(0077)
	os.Exit(orcaadapter.Main(os.Args[1:], os.Stdout, os.Stderr))
}
