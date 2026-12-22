// The reviewed OS/runtime manifest and authenticated parent/worker adapter
// have not been supplied. Deliberately no --live flag, arbitrary argv, or
// caller-controlled approval shortcut. Compile the worker for review only.
package main

import (
	"fmt"
	"io"
	"os"
)

func defaultEntry(errout io.Writer) int {
	fmt.Fprintln(errout, "G13 BLOCKED: no reviewed immutable-runtime and private worker attachment; no lookup started")
	return 3
}

func main() { os.Exit(defaultEntry(os.Stderr)) }
