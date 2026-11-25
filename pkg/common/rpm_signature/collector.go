package rpm_signature

import (
	"fmt"
	"iter"
	"regexp"
	"strings"

	cliWrappers "github.com/konflux-ci/konflux-build-cli/pkg/cliwrappers"
)

type Collector struct {
	rpmCli cliWrappers.RPMCliInterface
}

func NewCollector(rpmCli cliWrappers.RPMCliInterface) Collector {
	return Collector{rpmCli: rpmCli}
}

// Collect parses the RPM database in the dbPath directory
// and returns a list of packages with information about their signatures.
//
// Filters out gpg-pubkey packages. Those are never signed, so the information
// about their lack of signature is irrelevant.
//
// Uses the 'rpm' CLI on the host machine to parse the RPM database.
// Supports the v6 RPM signature format (which supports post-quantum cryptography),
// but the rpm version must be able to process the %{OPENPGP} query tag,
// which typically requires rpm>=6.0.
//
// Note: On RHEL, newer release of rpm 4.x tend to backport the patches necessary
// to process the %{OPENPGP} tag.
func (c *Collector) Collect(dbPath string) ([]Package, error) {
	queryResult, err := c.rpmCli.Query(cliWrappers.RPMQueryParams{
		All: true,
		// NEVRA1
		// formatted signature info, one per line
		// <empty line>
		// NEVRA2
		// ...
		QueryFormat: `%{NEVRA}\n[%{OPENPGP:pgpsig}\n]\n`,
		DBPath:      dbPath,
	})

	if err != nil {
		return nil, fmt.Errorf("querying RPM DB: %w", err)
	}

	var packages []Package
	for lines := range groupNonEmpty(strings.Lines(queryResult)) {
		nevra := strings.TrimSpace(lines[0])

		if nameFromNevra(nevra) == "gpg-pubkey" {
			continue
		}

		var signatures []Signature
		// Packages may contain duplicate signatures, de-duplicate them
		seen := make(map[Signature]struct{})

		for _, line := range lines[1:] {
			sig, err := parsePgpsigOutput(line)
			if err != nil {
				return nil, err
			}
			if _, exists := seen[sig]; !exists {
				signatures = append(signatures, sig)
				seen[sig] = struct{}{}
			}
		}

		if len(signatures) == 0 {
			signatures = append(signatures, Signature{KeyID: "unsigned"})
		}

		packages = append(packages, Package{NEVRA: nevra, Signatures: signatures})
	}

	return packages, nil
}

func groupNonEmpty(lines iter.Seq[string]) iter.Seq[[]string] {
	return func(yield func([]string) bool) {
		var group []string

		for line := range lines {
			if strings.TrimSpace(line) == "" {
				if len(group) > 0 {
					if !yield(group) {
						return
					}
					group = nil
				}
			} else {
				group = append(group, line)
			}
		}

		if len(group) > 0 {
			yield(group)
		}
	}
}

func nameFromNevra(nevra string) string {
	hyphenCount := 0
	// NEVRA is NAME-[EPOCH:]VERSION-RELEASE[.ARCH].
	// NAME can contain hyphens, other components cannot.
	// Search from the back. After finding the second hyphen, the rest is NAME.
	for i := len(nevra) - 1; i >= 0; i-- {
		if nevra[i] == '-' {
			hyphenCount++
			if hyphenCount == 2 {
				return nevra[:i]
			}
		}
	}
	return ""
}

// {pubkey algorithm name}/{hash algorithm name}, {date}, Key ID {hexadecimal}
var pgpsigRe = regexp.MustCompile("^([^/,]+/[^,]+), [^,]+, (?i:Key ID) ([a-fA-F0-9]+)$")

func parsePgpsigOutput(line string) (Signature, error) {
	line = strings.TrimSpace(line)
	matches := pgpsigRe.FindStringSubmatch(line)
	if len(matches) != 3 {
		return Signature{}, fmt.Errorf("unexpected output from rpm pgpsig formatter: %s", line)
	}
	scheme := matches[1]
	keyID := strings.ToLower(matches[2])
	return Signature{KeyID: keyID, Scheme: scheme}, nil
}
