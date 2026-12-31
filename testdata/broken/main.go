// Command broken stands in for a release that passes every check before the
// installation and then fails to start. Only the service test builds it.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println("1.2.0")
	} else if len(os.Args) < 2 || os.Args[1] != "check" {
		os.Exit(1)
	}
}
