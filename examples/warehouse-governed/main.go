package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: warehouse-governed-oracle SOURCE_DIR | --artifact-fixture")
		os.Exit(2)
	}
	var err error
	if os.Args[1] == "--artifact-fixture" {
		err = gradeArtifactFixture(os.Stdin, os.Stdout)
	} else {
		err = grade(os.Args[1], os.Stdout)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
