// Suave-connect lets an assistant on this computer reach the Suave keyboard on a phone in the same
// network. The assistant starts it and talks to it over standard input and output, as an MCP server.
//
//   - server.go: what the assistant asks, and the two tools that connect a phone
//   - phone.go: the encrypted connection to the phone, which takes no other device for it
//   - pair.go: connecting a phone for the first time, with the six digits
//   - discover.go: finding the phone in the network when its address is not known or has changed
//   - store.go: the one file that keeps the phone and its key
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// version is set by build.sh.
var version = "dev"

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version":
			fmt.Println("suave-connect", version)
			return
		case "forget":
			os.Exit(forget(os.Stdin))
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

// forget lets the user, and not an assistant, make room for another phone.
func forget(in *os.File) int {
	if info, err := in.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		fmt.Fprintln(os.Stderr, "Only you can do this: run it in a terminal yourself.")
		return 1
	}
	fmt.Print("This computer forgets your phone, and you can connect another one. Type yes to go on: ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(strings.ToLower(answer)) != "yes" {
		fmt.Println("Nothing was changed.")
		return 1
	}
	store, err := openStore()
	if err == nil {
		err = store.forget()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "suave-connect:", err)
		return 1
	}
	fmt.Println("Done. Ask your assistant to connect the phone.")
	return 0
}
