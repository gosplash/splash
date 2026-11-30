package main

import (
	"fmt"
	"os"
)

func main() {
	var err error
	switch {
	case len(os.Args) == 4 && os.Args[1] == "--promoted-fixture" && os.Args[2] == "--receipt-sha256":
		err = runPromotedFixture(os.Stdin, os.Stdout, os.Args[3])
	case len(os.Args) == 2 && os.Args[1] == "--typed-order-fixture":
		err = gradeTypedOrderFixture(os.Stdin, os.Stdout)
	case len(os.Args) == 2 && os.Args[1] == "--artifact-fixture":
		err = gradeArtifactFixture(os.Stdin, os.Stdout)
	case len(os.Args) == 2 && os.Args[1] != "--promoted-fixture":
		err = grade(os.Args[1], os.Stdout)
	default:
		fmt.Fprintln(os.Stderr, "usage: warehouse-governed-oracle SOURCE_DIR | --artifact-fixture | --typed-order-fixture | --promoted-fixture --receipt-sha256 SHA256")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
