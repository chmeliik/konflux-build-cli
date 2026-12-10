package rpm_signature

import (
	"errors"
	"strings"
	"testing"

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

func TestCollector_Collect(t *testing.T) {
	g := NewWithT(t)

	rsaSha256 := "RSA/SHA256, Thu Jul 16 03:19:54 2026, Key ID 655a4b02f577861e"
	rsaSha256KeyID := "655a4b02f577861e"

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
			QueryFormat: `%{NEVRA}\n[%{OPENPGP:pgpsig}\n]\n`,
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
		ecdsaSig := "ECDSA/SHA512, Tue Dec  8 16:00:00 2026, Key ID deadbeefdeadbeef"
		ecdsaKeyID := "deadbeefdeadbeef"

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
		sig := "RSA/SHA256, Tue Dec  8 16:00:00 2026, Key ID 1234567890abcdef"
		sameWithDifferentTimestamp := "RSA/SHA256, Tue Dec  8 17:00:00 2026, Key ID 1234567890abcdef"
		different := "RSA/SHA256, Tue Dec  8 16:00:00 2026, Key ID deadbeefdeadbeef"

		output := strings.Join([]string{
			"first-1.0-1.noarch",
			sig,
			sig,
			sameWithDifferentTimestamp,
			different,
			"",
			"second-2.0-1.noarch",
			different,
			different,
			"",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{
			{NEVRA: "first-1.0-1.noarch", Signatures: []Signature{
				{KeyID: "1234567890abcdef", Scheme: "RSA/SHA256"},
				{KeyID: "deadbeefdeadbeef", Scheme: "RSA/SHA256"},
			}},
			{NEVRA: "second-2.0-1.noarch", Signatures: []Signature{
				{KeyID: "deadbeefdeadbeef", Scheme: "RSA/SHA256"},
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

	t.Run("should report unknown algorithm as reported by rpm", func(t *testing.T) {
		output := strings.Join([]string{
			"package-1.0-1.noarch",
			"Unknown public key algorithm/Unknown hash algorithm, Tue Dec  8 16:00:00 2026, Key ID abcdef1234567890",
			"",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{{
			NEVRA: "package-1.0-1.noarch",
			Signatures: []Signature{{
				KeyID:  "abcdef1234567890",
				Scheme: "Unknown public key algorithm/Unknown hash algorithm",
			}},
		}}))
	})

	t.Run("should be somewhat tolerant to output formatting differences", func(t *testing.T) {
		output := strings.Join([]string{
			"first-1.0-1.noarch",
			"RSA/SHA256, arbitrary date, KEY ID ABCDEF1234567890",
			"",
			"second-1.0-1.noarch",
			"RSA/SHA256, arbitrary date, key id DEADBEEFdeadbeef",
		}, "\n")

		packages, err := collectFromOutput(output)

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(packages).To(Equal([]Package{
			{
				NEVRA: "first-1.0-1.noarch",
				Signatures: []Signature{{
					KeyID:  "abcdef1234567890",
					Scheme: "RSA/SHA256",
				}},
			},
			{
				NEVRA: "second-1.0-1.noarch",
				Signatures: []Signature{{
					KeyID:  "deadbeefdeadbeef",
					Scheme: "RSA/SHA256",
				}},
			},
		}))

	})

	t.Run("should return error if the output is in unexpected format", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			line string
		}{
			{"too many fields", "RSA/SHA256, date, something else, Key ID deadbeefdeadbeef"},
			{"no slash in schema", "RSA-SHA256, date, Key ID deadbeefdeadbeef"},
			{"key id not at the end", "RSA/SHA256, Key ID deadbeefdeadbeef, date"},
			{"no Key ID words", "RSA/SHA256, date, Fingerprint deadbeefdeadbeef"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := collectFromOutput("package-1.0-1.noarch\n" + tc.line + "\n")
				g.Expect(err).To(MatchError("unexpected output from rpm pgpsig formatter: " + tc.line))
			})
		}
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
}
