// Interactive CLI for the Go half of the v0.0 warm-up. Mirrors rust-kv's CLI
// so the two can be exercised the same way by hand.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	kvstore "glasshouse/warmup/go-kv"
)

func main() {
	path := "go-kv.wal"
	if len(os.Args) > 1 {
		path = os.Args[1]
	}

	store, replayed, stoppedEarly, err := kvstore.Open(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	defer store.Close()

	fmt.Printf("opened %s\n", path)
	note := ""
	if stoppedEarly {
		note = " (stopped early: a torn/corrupt trailing record was dropped, as expected after a crash)"
	}
	fmt.Printf("replayed %d record(s) from the WAL%s\n", replayed, note)
	fmt.Printf("%d key(s) currently live. commands: put <k> <v> | get <k> | delete <k> | len | quit\n", store.Len())

	scanner := bufio.NewScanner(os.Stdin)
	for {
		fmt.Print("> ")
		if !scanner.Scan() {
			break
		}
		fields := strings.Fields(scanner.Text())
		switch {
		case len(fields) == 3 && fields[0] == "put":
			if err := store.Put([]byte(fields[1]), []byte(fields[2])); err != nil {
				fmt.Println("error:", err)
				continue
			}
			fmt.Println("ok")
		case len(fields) == 2 && fields[0] == "get":
			if v, ok := store.Get([]byte(fields[1])); ok {
				fmt.Println(string(v))
			} else {
				fmt.Println("(not found)")
			}
		case len(fields) == 2 && fields[0] == "delete":
			if err := store.Delete([]byte(fields[1])); err != nil {
				fmt.Println("error:", err)
				continue
			}
			fmt.Println("ok")
		case len(fields) == 1 && fields[0] == "len":
			fmt.Println(store.Len())
		case len(fields) == 1 && (fields[0] == "quit" || fields[0] == "exit"):
			return
		case len(fields) == 0:
			continue
		default:
			fmt.Println("commands: put <k> <v> | get <k> | delete <k> | len | quit")
		}
	}
}
