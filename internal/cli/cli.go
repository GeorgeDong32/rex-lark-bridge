package cli

import (
	"fmt"
	"io"
)

// Main routes one command and returns the process's exit code.
func Main(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stdout, "usage: rex-lark <command>")
		return 1
	}
	fmt.Fprintln(stderr, "unknown command: "+args[0])
	return 1
}
