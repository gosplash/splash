package warehouse

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"strings"

	"gosplash.dev/splash/internal/bytecode"
	"gosplash.dev/splash/internal/ir"
	"gosplash.dev/splash/internal/vm"
)

const (
	maxTypedOrderEnvelope  = ((bytecode.MaxClosedApplicationBytes + 2) / 3 * 4) + 2*((maxPromotionReceiptBytes+2)/3*4) + 128
	hostedTypedOrderPrefix = "splash-hosted-warehouse-typed-order-promotion-v1:sha256:"
	localTypedOrderPrefix  = "splash-governed-warehouse-typed-order-promotion-v1:sha256:"
)

var typedOrderDeclaration = ir.ToolDeclaration{
	Path: "commit_order.splash", Module: "governed_order", Name: "commit_order",
}

// LoadPromotedTypedOrderRuntime checks one typed commit envelope against the
// raw hosted receipt SHA-256 supplied separately as 64 lowercase hex digits.
// The trusted supervisor authenticates the envelope's origin and freshness
// and supplies the pin before loading. Invocation requires a separate grant
// and durable issuance for the target and exact order.
func LoadPromotedTypedOrderRuntime(input io.Reader, expectedReceipt string, output io.Writer, limits vm.Limits) (*vm.Runtime, error) {
	if !lowerHex(expectedReceipt, 64) {
		return nil, errors.New("invalid hosted promotion receipt SHA-256")
	}
	if input == nil {
		return nil, errors.New("nil typed order envelope")
	}
	data, err := io.ReadAll(io.LimitReader(input, maxTypedOrderEnvelope+1))
	if err != nil {
		return nil, fmt.Errorf("read promoted typed order: %w", err)
	}
	if len(data) > maxTypedOrderEnvelope {
		return nil, errors.New("promoted typed order input exceeds the byte limit")
	}
	var hosted, local, commit []byte
	if err := readPromotionEnvelope(data, map[string]promotionEnvelopeField{
		"hostedReceipt": {&hosted, maxPromotionReceiptBytes},
		"localReceipt":  {&local, maxPromotionReceiptBytes},
		"commit":        {&commit, bytecode.MaxClosedApplicationBytes},
	}); err != nil {
		return nil, err
	}
	hostedDigest := sha256.Sum256(hosted)
	if fmt.Sprintf("%x", hostedDigest) != expectedReceipt {
		return nil, errors.New("hosted promotion receipt digest mismatch")
	}
	commitDigest := sha256.Sum256(commit)
	if err := admitPromotedTypedOrder(hosted, local, len(commit), commitDigest); err != nil {
		return nil, err
	}
	return vm.NewPromotedReservationBatchToolRuntime(commit, typedOrderDeclaration, output, limits, hostedDigest, commitDigest)
}

func admitPromotedTypedOrder(hostedBytes, localBytes []byte, size int, commitDigest [sha256.Size]byte) error {
	hosted := readReceiptObject(hostedBytes)
	candidate := hosted.candidate()
	localDigest, localID := hosted.text("localReceiptSha256"), hosted.text("localPromotionId")
	origins := hosted.object("origins")
	if hosted.number("schemaVersion") != 2 || candidate.repository == "" ||
		!strings.HasPrefix(candidate.ref, "refs/heads/") || candidate.ref == "refs/heads/" || !lowerHex(candidate.commit, 40) ||
		!taggedDigest(hosted.text("hostedPromotionId"), hostedTypedOrderPrefix) ||
		!lowerHex(localDigest, 64) || !taggedDigest(localID, localTypedOrderPrefix) ||
		len(origins) != 1 || origins.object("commit") == nil {
		return errors.New("invalid typed hosted promotion receipt")
	}
	if digestText(localBytes) != localDigest {
		return errors.New("local promotion receipt digest mismatch")
	}
	local := readReceiptObject(localBytes)
	oracle, records := local.object("oracle"), local.object("artifacts")
	if local.number("schemaVersion") != 1 || local.text("promotionId") != localID ||
		oracle.text("kind") != "warehouse-governed-typed-order-fixture" ||
		!taggedDigest(oracle.text("transcriptDigest"), "sha256:") ||
		len(records) != 1 || records.object("commit") == nil {
		return errors.New("invalid typed local promotion receipt")
	}
	if local.candidate() != candidate {
		return errors.New("promotion candidate mismatch")
	}
	integrationID := origins.object("commit").text("integrationId")
	record := records.object("commit")
	if !taggedDigest(integrationID, integrationPrefix) || record.text("integrationId") != integrationID {
		return errors.New("promoted commit integration mismatch")
	}
	artifact := record.object("artifact")
	selection := artifact.object("selection")
	tool := selection.object("tool")
	if artifact.text("name") != "commit.spb" || artifact.text("kind") != "splash-vm-governed-bytecode" ||
		artifact.number("formatVersion") != bytecode.GovernedArtifactVersion ||
		artifact.number("profile") != bytecode.GovernedBatchToolArtifactProfile ||
		len(selection) != 2 || selection.text("entry") != typedOrderDeclaration.Path ||
		len(tool) != 3 || tool.text("path") != typedOrderDeclaration.Path ||
		tool.text("module") != typedOrderDeclaration.Module || tool.text("name") != typedOrderDeclaration.Name {
		return errors.New("invalid promoted typed commit artifact record")
	}
	if artifact.number("size") != int64(size) || artifact.text("digest") != fmt.Sprintf("sha256:%x", commitDigest) {
		return errors.New("promoted commit artifact digest mismatch")
	}
	return nil
}
