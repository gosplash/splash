package main

import (
	"fmt"
	"io"
	"os"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
	"gosplash.dev/splash/internal/vm"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "typed admission requires an independently supplied receipt digest")
		os.Exit(2)
	}
	runtime, err := warehouse.LoadPromotedTypedOrderRuntime(os.Stdin, os.Args[1], io.Discard,
		vm.Limits{Instructions: 4096, Frames: 12})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	target, ok := runtime.DurableReservationTarget()
	if !ok {
		fmt.Fprintln(os.Stderr, "typed admission did not bind an invocation target")
		os.Exit(1)
	}
	fmt.Printf("%s\n%x\n%x\n", target.Role, target.ReceiptDigest, target.ArtifactDigest)
}
