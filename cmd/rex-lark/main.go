package main

import (
	"os"
	"syscall"

	"github.com/GeorgeDong32/rex-lark-bridge/internal/cli"
)

// The config directory, state.db (with live bind codes), the socket and the inbox are owner-only whatever
// the shell's umask: files are created private from the first byte, not chmodded afterwards.
func main() {
	syscall.Umask(0077)
	os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr))
}
