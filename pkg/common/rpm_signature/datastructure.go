package rpm_signature

// https://github.com/konflux-ci/architecture/blob/567928bf3520822d8e50dc39e7f19cd00cbb2140/ADR/0072-rpm-signature-policy-via-conforma-on-the-image-sbom.md#rpm-signaturesjson-hand-off-to-mobster
type RpmSignatures struct {
	Reason   *Reason   `json:"reason,omitempty"`
	Packages []Package `json:"packages,omitempty"`
}

type Reason struct {
	Code   ReasonCode `json:"code"`
	Detail string     `json:"detail,omitempty"`
}

type ReasonCode string

const (
	CollectionFailed ReasonCode = "COLLECTION_FAILED"
	NoRPMDatabase    ReasonCode = "NO_RPM_DATABASE"
	RPMDatabaseEmpty ReasonCode = "RPM_DATABASE_EMPTY"
)

type Package struct {
	// The ADR specifies "name", but the value should be the NEVRA
	NEVRA      string      `json:"name"`
	Signatures []Signature `json:"signatures"`
}

type Signature struct {
	KeyID  string `json:"key_id"`
	Scheme string `json:"scheme"`
}
