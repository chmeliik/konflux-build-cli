package rpm_signature

import (
	"bytes"
	"crypto"
	_ "crypto/sha256"
	_ "crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	. "github.com/onsi/gomega"

	cliWrappers "github.com/konflux-ci/konflux-build-cli/pkg/cliwrappers"
)

type mockRPMCli struct {
	queryFunc func(cliWrappers.RPMQueryParams) (string, error)
}

func (m *mockRPMCli) Query(params cliWrappers.RPMQueryParams) (string, error) {
	return m.queryFunc(params)
}

func collectFromOutput(output string) ([]Package, error) {
	rpmCli := &mockRPMCli{queryFunc: func(cliWrappers.RPMQueryParams) (string, error) {
		return output, nil
	}}
	collector := NewCollector(rpmCli)
	return collector.Collect("")
}

type signatureSpec struct {
	algo  packet.PublicKeyAlgorithm
	curve packet.Curve // only for ECDSA
	hash  crypto.Hash
	// Generate a v6 key and signature instead of v4
	v6 bool
}

// newSignature creates a real signature with a freshly generated key.
// Return the base64-encoded packet, as printed by rpm, and the expected key ID.
func newSignature(t *testing.T, spec signatureSpec) (string, string) {
	t.Helper()
	g := NewWithT(t)

	config := &packet.Config{
		Algorithm: spec.algo,
		Curve:     spec.curve,
		RSABits:   2048,
		V6Keys:    spec.v6,
	}
	entity, err := openpgp.NewEntity("test", "", "test@example.com", config)
	g.Expect(err).ToNot(HaveOccurred())
	key := entity.PrivateKey

	sig := &packet.Signature{
		SigType:      packet.SigTypeBinary,
		PubKeyAlgo:   key.PubKeyAlgo,
		Hash:         spec.hash,
		CreationTime: time.Now(),
		IssuerKeyId:  &key.KeyId,
	}

	if spec.v6 {
		sig.Version = 6
		// v6 signatures have no issuer key ID, the key ID is the fingerprint prefix
		sig.IssuerKeyId = nil
	}

	hasher, err := sig.PrepareSign(config)
	g.Expect(err).ToNot(HaveOccurred())
	hasher.Write([]byte("data"))
	g.Expect(sig.Sign(hasher, key, config)).To(Succeed())

	var buf bytes.Buffer
	g.Expect(sig.Serialize(&buf)).To(Succeed())

	base64packet := base64.StdEncoding.EncodeToString(buf.Bytes())
	expectedKeyID := fmt.Sprintf("%016x", key.KeyId)
	return base64packet, expectedKeyID
}

func TestCollector_Collect(t *testing.T) {
	g := NewWithT(t)

	rsaSha256, rsaSha256KeyID := newSignature(t, signatureSpec{
		algo: packet.PubKeyAlgoRSA, hash: crypto.SHA256,
	})

	t.Run("should query all packages with the expected format and DB path", func(t *testing.T) {
		var capturedParams cliWrappers.RPMQueryParams
		rpmCli := &mockRPMCli{queryFunc: func(params cliWrappers.RPMQueryParams) (string, error) {
			capturedParams = params
			return "", nil
		}}
		collector := NewCollector(rpmCli)

		_, err := collector.Collect("/path/to/rpmdb")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(capturedParams).To(Equal(cliWrappers.RPMQueryParams{
			All:         true,
			QueryFormat: `%{NEVRA}\n[%{OPENPGP}\n]\n`,
			DBPath:      "/path/to/rpmdb",
		}))
	})

	t.Run("should return no packages for empty output", func(t *testing.T) {
		packages, err := collectFromOutput("")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(BeEmpty())
	})

	t.Run("should collect a signed package", func(t *testing.T) {
		packages, err := collectFromOutput("bash-5.2.26-3.fc40.x86_64\n" + rsaSha256 + "\n\n")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{{
			NEVRA:      "bash-5.2.26-3.fc40.x86_64",
			Signatures: []Signature{{KeyID: rsaSha256KeyID, Scheme: "RSA/SHA256"}},
		}}))
	})

	t.Run("should collect multiple signatures of one package in order", func(t *testing.T) {
		ecdsaSig, ecdsaKeyID := newSignature(t, signatureSpec{
			algo: packet.PubKeyAlgoECDSA, curve: packet.CurveNistP256, hash: crypto.SHA512,
		})

		packages, err := collectFromOutput("bash-5.2.26-3.fc40.x86_64\n" + rsaSha256 + "\n" + ecdsaSig + "\n\n")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{{
			NEVRA: "bash-5.2.26-3.fc40.x86_64",
			Signatures: []Signature{
				{KeyID: rsaSha256KeyID, Scheme: "RSA/SHA256"},
				{KeyID: ecdsaKeyID, Scheme: "ECDSA/SHA512"},
			},
		}}))
	})

	t.Run("should mark packages without signatures as unsigned", func(t *testing.T) {
		packages, err := collectFromOutput("bash-5.2.26-3.fc40.x86_64\n\n")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{{
			NEVRA:      "bash-5.2.26-3.fc40.x86_64",
			Signatures: []Signature{{KeyID: "unsigned"}},
		}}))
	})

	t.Run("should collect multiple packages in order", func(t *testing.T) {
		output := strings.Join([]string{
			"first-1.0-1.noarch",
			rsaSha256,
			"",
			"second-2.0-1.noarch",
			"",
			"third-3.0-1.noarch",
			rsaSha256,
			"",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{
			{NEVRA: "first-1.0-1.noarch", Signatures: []Signature{{KeyID: rsaSha256KeyID, Scheme: "RSA/SHA256"}}},
			{NEVRA: "second-2.0-1.noarch", Signatures: []Signature{{KeyID: "unsigned"}}},
			{NEVRA: "third-3.0-1.noarch", Signatures: []Signature{{KeyID: rsaSha256KeyID, Scheme: "RSA/SHA256"}}},
		}))
	})

	t.Run("should deduplicate signatures", func(t *testing.T) {
		rsaSha256_2, rsaSha256KeyID_2 := newSignature(t, signatureSpec{
			algo: packet.PubKeyAlgoRSA, hash: crypto.SHA256,
		})

		output := strings.Join([]string{
			"first-1.0-1.noarch",
			rsaSha256,
			rsaSha256,
			rsaSha256_2,
			"",
			"second-2.0-1.noarch",
			rsaSha256_2,
			rsaSha256_2,
			"",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{
			{NEVRA: "first-1.0-1.noarch", Signatures: []Signature{
				{KeyID: rsaSha256KeyID, Scheme: "RSA/SHA256"},
				{KeyID: rsaSha256KeyID_2, Scheme: "RSA/SHA256"},
			}},
			{NEVRA: "second-2.0-1.noarch", Signatures: []Signature{
				{KeyID: rsaSha256KeyID_2, Scheme: "RSA/SHA256"},
			}},
		}))
	})

	t.Run("should tolerate extra blank lines and missing trailing newline", func(t *testing.T) {
		output := "\n\nfirst-1.0-1.noarch\n  \n\n\nsecond-2.0-1.noarch"

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(HaveLen(2))
		g.Expect(packages[0].NEVRA).To(Equal("first-1.0-1.noarch"))
		g.Expect(packages[1].NEVRA).To(Equal("second-2.0-1.noarch"))
	})

	t.Run("should skip gpg-pubkey packages", func(t *testing.T) {
		output := "gpg-pubkey-fd431d51-4ae0493b\n\n" +
			"bash-5.2.26-3.fc40.x86_64\n" + rsaSha256 + "\n\n"

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(HaveLen(1))
		g.Expect(packages[0].NEVRA).To(Equal("bash-5.2.26-3.fc40.x86_64"))
	})

	t.Run("should preserve packages whose name only starts with gpg-pubkey", func(t *testing.T) {
		output := strings.Join([]string{
			"gpg-pubkey-foo-1.0-1.noarch",
			"",
			"gpg-pubkeys-1.0-1.noarch",
			"",
			"gpg-pubkey-fd431d51-4ae0493b",
			"",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(HaveLen(2))
		g.Expect(packages[0].NEVRA).To(Equal("gpg-pubkey-foo-1.0-1.noarch"))
		g.Expect(packages[1].NEVRA).To(Equal("gpg-pubkeys-1.0-1.noarch"))
	})

	t.Run("should return error if the RPM query fails", func(t *testing.T) {
		queryErr := errors.New("rpm failed")
		rpmCli := &mockRPMCli{queryFunc: func(cliWrappers.RPMQueryParams) (string, error) {
			return "", queryErr
		}}
		collector := NewCollector(rpmCli)

		packages, err := collector.Collect("")

		g.Expect(packages).To(BeNil())
		g.Expect(err).To(MatchError(ContainSubstring("querying RPM DB: rpm failed")))
		g.Expect(errors.Is(err, queryErr)).To(BeTrue())
	})

	t.Run("should return error for invalid base64", func(t *testing.T) {
		output := "first-1.0-1.noarch\n" + rsaSha256 + "\n\n" +
			"second-1.0-1.noarch\nthis is not base64!\n\n"

		packages, err := collectFromOutput(output)

		g.Expect(packages).To(BeNil())
		g.Expect(err).To(MatchError(And(
			ContainSubstring("parsing raw %{OPENPGP} output"),
			ContainSubstring("decoding base64 PGP packet"),
		)))
	})

	t.Run("should return error if the data is not an OpenPGP packet", func(t *testing.T) {
		notAPacket := base64.StdEncoding.EncodeToString([]byte("hello"))

		_, err := collectFromOutput("pkg-1.0-1.noarch\n" + notAPacket + "\n\n")

		g.Expect(err).To(MatchError(And(
			ContainSubstring("parsing raw %{OPENPGP} output"),
			ContainSubstring("reading openpgp packet"),
		)))
	})

	t.Run("should return error if the packet is not a signature", func(t *testing.T) {
		const newFormatUserIDTag = 0xC0 | 13
		userIDPacket := base64.StdEncoding.EncodeToString(append([]byte{newFormatUserIDTag, 3}, "bob"...))

		_, err := collectFromOutput("pkg-1.0-1.noarch\n" + userIDPacket + "\n\n")

		g.Expect(err).To(MatchError(ContainSubstring(
			"unexpected packet type *packet.UserId (expected *packet.Signature)")))
	})

	t.Run("should derive the key ID from the fingerprint of v6 signatures", func(t *testing.T) {
		sig, wantKeyID := newSignature(t, signatureSpec{
			algo: packet.PubKeyAlgoEd25519, hash: crypto.SHA256, v6: true,
		})

		packages, err := collectFromOutput("pkg-1.0-1.noarch\n" + sig + "\n\n")

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages[0].Signatures).To(Equal([]Signature{
			{KeyID: wantKeyID, Scheme: "Ed25519/SHA256"},
		}))
	})
}

func TestAlgorithmNames(t *testing.T) {
	g := NewWithT(t)

	// The go-crypto parser rejects unknown algorithms, so the fallbacks
	// can't be reached through Collect.
	t.Run("should return placeholders for unknown algorithms", func(t *testing.T) {
		g.Expect(pubKeyAlgorithmName(packet.PublicKeyAlgorithm(200))).To(Equal("Unknown public key algorithm"))
		g.Expect(pubKeyAlgorithmName(packet.PublicKeyAlgorithm(4))).To(Equal("Unknown public key algorithm"))
		g.Expect(hashAlgorithmName(crypto.Hash(200))).To(Equal("Unknown hash algorithm"))
		g.Expect(hashAlgorithmName(crypto.BLAKE2b_256)).To(Equal("Unknown hash algorithm"))
	})
}
