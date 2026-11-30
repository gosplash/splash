package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"

	"gosplash.dev/splash/examples/warehouse-governed/internal/warehouse"
)

func runPromotedFixture(input io.Reader, output io.Writer, expectedReceipt string) error {
	fixture, err := warehouse.LoadPromotedFixture(input, expectedReceipt)
	if err != nil {
		return err
	}
	var evidence bytes.Buffer
	if err := gradeArtifactPrograms(fixture, &evidence); err != nil {
		return err
	}
	if fmt.Sprintf("sha256:%x", sha256.Sum256(evidence.Bytes())) != fixture.TranscriptDigest() {
		return errors.New("promoted Warehouse transcript digest mismatch")
	}
	_, err = evidence.WriteTo(output)
	return err
}
