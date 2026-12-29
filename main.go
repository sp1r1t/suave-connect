// Suave-connect lets an assistant on this computer reach the Suave keyboard on a phone in the same
// network. The assistant starts it and talks to it over standard input and output, as an MCP server.
package main

import (
	"fmt"
	"os"
)

// version is set by build.sh.
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version":
			fmt.Println("suave-connect", version)
			return
		default:
			fmt.Println("An assistant starts suave-connect by itself, as an MCP server. See the README.")
			os.Exit(2)
		}
	}
	store, err := openStore()
	if err != nil {
		fmt.Fprintln(os.Stderr, "suave-connect:", err)
		os.Exit(1)
	}
	newServer(store, os.Stdout).serve(os.Stdin)
}
