package rpm_signature

import (
	"bytes"
	"crypto"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"iter"
	"strings"

	"github.com/ProtonMail/go-crypto/openpgp/packet"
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
		// base64-encoded signatures, one per line
		// <empty line>
		// NEVRA2
		// ...
		QueryFormat: `%{NEVRA}\n[%{OPENPGP}\n]\n`,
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
			sig, err := parseB64Signature(line)
			if err != nil {
				return nil, fmt.Errorf("parsing raw %%{OPENPGP} output: %w", err)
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

func parseB64Signature(b64packet string) (Signature, error) {
	pktBytes, err := base64.StdEncoding.DecodeString(b64packet)
	if err != nil {
		return Signature{}, fmt.Errorf("decoding base64 PGP packet: %w", err)
	}

	pkt, err := packet.Read(bytes.NewReader(pktBytes))
	if err != nil {
		return Signature{}, fmt.Errorf("reading openpgp packet: %w", err)
	}

	sig, ok := pkt.(*packet.Signature)
	if !ok {
		return Signature{}, fmt.Errorf("unexpected packet type %T (expected *packet.Signature)", pkt)
	}

	var keyID string

	// IssuerKeyId will never be set for v6 keys, but should be set for older ones.
	if sig.IssuerKeyId != nil {
		// Key ID should be 16 hex characters, pad with leading 0s if necessary.
		keyID = fmt.Sprintf("%016x", *sig.IssuerKeyId)
	} else if sig.Version == 6 && len(sig.IssuerFingerprint) >= 8 {
		// Compute the key ID ourselves for v6 keys.
		// https://datatracker.ietf.org/doc/html/rfc9580#section-5.5.4
		keyID = hex.EncodeToString(sig.IssuerFingerprint[:8])
	}

	if keyID == "" {
		return Signature{}, fmt.Errorf(
			"could not determine signature key ID (version=%d, fingerprint=%s)",
			sig.Version, sig.IssuerFingerprint)
	}

	scheme := fmt.Sprintf("%s/%s", pubKeyAlgorithmName(sig.PubKeyAlgo), hashAlgorithmName(sig.Hash))
	return Signature{KeyID: keyID, Scheme: scheme}, nil
}

// https://github.com/rpm-software-management/rpm/blob/4c609d887e076bf6b34d0a361e9996a7ee1c5f64/rpmio/rpmpgpval.hh#L82
var hashAlgorithmNames = []string{
	// Note: this is a string slice indexed by the integer values of the crypto.* constants
	crypto.MD5:       "MD5",
	crypto.SHA1:      "SHA1",
	crypto.RIPEMD160: "RIPEMD160",
	// These don't exist in the stdlib crypto package and go-crypto never returns them
	// crypto.MD2:         "MD2",
	// crypto.TIGER192:    "TIGER192",
	// crypto.HAVAL_5_160: "HAVAL-5-160",
	crypto.SHA256:   "SHA256",
	crypto.SHA384:   "SHA384",
	crypto.SHA512:   "SHA512",
	crypto.SHA224:   "SHA224",
	crypto.SHA3_256: "SHA3-256",
	crypto.SHA3_512: "SHA3-512",
}

func hashAlgorithmName(h crypto.Hash) string {
	if int(h) >= len(hashAlgorithmNames) || hashAlgorithmNames[h] == "" {
		return "Unknown hash algorithm"
	}
	return hashAlgorithmNames[h]
}

// https://github.com/rpm-software-management/rpm/blob/4c609d887e076bf6b34d0a361e9996a7ee1c5f64/include/rpm/rpmpgp.h#L99
// https://github.com/rpm-software-management/rpm/blob/4c609d887e076bf6b34d0a361e9996a7ee1c5f64/rpmio/rpmpgpval.hh#L30
var pubKeyAlgorithmNames = []string{
	1:  "RSA",
	2:  "RSA(Encrypt-Only)",
	3:  "RSA(Sign-Only)",
	16: "Elgamal(Encrypt-Only)",
	17: "DSA",
	18: "Elliptic Curve",
	19: "ECDSA",
	20: "Elgamal",
	21: "Diffie-Hellman (X9.42)",
	22: "EdDSA",
	25: "X25519",
	26: "X448",
	27: "Ed25519",
	28: "Ed448",
	30: "ML-DSA-65+Ed25519",
	31: "ML-DSA-87+Ed448",
	32: "SLH-DSA-SHAKE-128s",
	33: "SLH-DSA-SHAKE-128f",
	34: "SLH-DSA-SHAKE-256s",
	35: "ML-KEM-768+X25519",
	36: "ML-KEM-1024+X448",
}

func pubKeyAlgorithmName(a packet.PublicKeyAlgorithm) string {
	if int(a) >= len(pubKeyAlgorithmNames) || pubKeyAlgorithmNames[a] == "" {
		return "Unknown public key algorithm"
	}
	return pubKeyAlgorithmNames[a]
}
