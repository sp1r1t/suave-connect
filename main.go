// Suave-connect lets an assistant on this computer reach the Suave keyboard on a phone in the same
// network. The assistant starts it and talks to it over standard input and output, as an MCP server.
//
//   - server.go: what the assistant asks, and the two tools that connect a phone
//   - phone.go: the encrypted connection to a phone, which takes no other device for it
//   - pair.go: connecting a phone for the first time, with the six digits
//   - discover.go: finding the phone in the network when its address is not known or has changed
//   - store.go: the one file that keeps the phones and their keys
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"strconv"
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

// forget lets the user, and not an assistant, remove a phone.
func forget(in *os.File) int {
	if info, err := in.Stat(); err != nil || info.Mode()&os.ModeCharDevice == 0 {
		fmt.Fprintln(os.Stderr, "Only you can do this: run it in a terminal yourself.")
		return 1
	}
	store, err := openStore()
	if err == nil {
		err = forgetOne(store, in, os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "suave-connect:", err)
		return 1
	}
	return 0
}

func forgetOne(store *Store, in io.Reader, out io.Writer) error {
	phones := store.phones()
	if len(phones) == 0 {
		fmt.Fprintln(out, "No phone is connected.")
		return nil
	}
	for i, p := range phones {
		fmt.Fprintf(out, "%d  %s, connected %s\n", i+1, p.Name, p.Since.Local().Format("2 January 2006, 15:04"))
	}
	fmt.Fprint(out, "Type the number of the phone this computer should forget, or only Enter to keep all: ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	number, err := strconv.Atoi(strings.TrimSpace(answer))
	if err != nil || number < 1 || number > len(phones) {
		fmt.Fprintln(out, "Nothing was changed.")
		return nil
	}
	if err := store.forget(phones[number-1].Certificate); err != nil {
		return err
	}
	fmt.Fprintln(out, "Done:", phones[number-1].Name, "is forgotten.")
	return nil
}
