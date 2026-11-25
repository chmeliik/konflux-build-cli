package integration_tests_framework

import (
	"fmt"
	"regexp"
	"strings"
)

// UBI images don't have v6.x of RPM tooling (needed to build V6 RPMs) nor Sequoia
const builderBase = "registry.fedoraproject.org/fedora-minimal:45@sha256:ce5dc5b0087e5be13bef8dd3393258aee7789a3b2276fc8c91ecbce1acd14abb"

type RpmBuilderContainer struct {
	TestRunnerContainer
}

// NewRpmBuilderContainer returns a container ready to build and sign RPMs.
// The container uses topdir (a directory from the host) as the RPM %_topdir,
// i.e. the directory with the ./SPECS/, ./RPMS/ etc. subdirectories.
func NewRpmBuilderContainer(topdir string) (r *RpmBuilderContainer, err error) {
	c := NewTestRunnerContainer("kbc-rpm-builder", builderBase)
	c.SetUser("root")
	c.AddVolumeWithOptions(topdir, topdir, "z")

	if err = c.Start(); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			c.Delete()
		}
	}()

	if err = c.ExecuteCommand("microdnf", "-y", "install", "rpm-build", "rpm-sign", "sequoia-sq"); err != nil {
		return nil, fmt.Errorf("failed to install packages needed to build RPMs: %w", err)
	}

	if err = c.CreateFileInContainer("/root/.rpmmacros", "%_topdir "+topdir+"\n"); err != nil {
		return nil, fmt.Errorf("failed to set _topdir in /root/.rpmmacros: %w", err)
	}

	r = &RpmBuilderContainer{TestRunnerContainer: *c}
	return r, nil
}

type RFCProfile string

// --profile values for Sequoia
const (
	RFC4880 RFCProfile = "rfc4880"
	RFC9580 RFCProfile = "rfc9580"
)

type SigningAlgorithm string

// --signing-algorithm values for Sequoia
const (
	RSA2k           SigningAlgorithm = "rsa2k"
	RSA3k           SigningAlgorithm = "rsa3k"
	RSA4k           SigningAlgorithm = "rsa4k"
	ED25519         SigningAlgorithm = "ed25519"
	ED448           SigningAlgorithm = "ed448"
	NISTp256        SigningAlgorithm = "nistp256"
	NISTp384        SigningAlgorithm = "nistp384"
	NISTp521        SigningAlgorithm = "nistp521"
	MLDSA65_ED25519 SigningAlgorithm = "mldsa65-ed25519"
	MLDSA87_ED448   SigningAlgorithm = "mldsa87-ed448"
	// Algorithms that Sequoia considers insecure and won't allow to be used for signing
	// DSA2k           SigningAlgorithm = "dsa2k"
	// DSA3k           SigningAlgorithm = "dsa3k"
	// BrainPoolp256   SigningAlgorithm = "brainpoolp256"
	// BrainPoolp384   SigningAlgorithm = "brainpoolp384"
	// BrainPoolp512   SigningAlgorithm = "brainpoolp512"
	// SLHDSA128s      SigningAlgorithm = "slhdsa128s"
	// SLHDSA128f      SigningAlgorithm = "slhdsa128f"
	// SLHDSA256s      SigningAlgorithm = "slhdsa256s"
)

type SqKey struct {
	UserID           string
	RFCProfile       RFCProfile
	SigningAlgorithm SigningAlgorithm
	PrimaryKeyID     string
	SigningKeyID     string
}

// GenerateSigningKey generates a key using Sequoia PGP and
// returns information about the key including the primary key ID and signing subkey ID.
//
// Generating a key with sequoia creates a primary key plus separate subkeys per use case.
// By default it creates 3 subkeys (one for signing, one for authentication, one for encryption).
// We configure it to only create the signing subkey.
//
// When using a sequoia key to sign RPMs, we need to supply the key ID of the primary key.
// However, sequoia actually signs the RPM with the signing subkey.
// The key ID that we will find in the RPM's signature header is the one of the signing subkey.
func (r *RpmBuilderContainer) GenerateSigningKey(
	userid string, rfcProfile RFCProfile, signingAlgorithm SigningAlgorithm,
) (SqKey, error) {
	_, stderr, err := r.ExecuteCommandWithOutput(
		"sq",
		"key",
		"generate",
		"--batch",
		"--own-key",
		"--without-password",
		// strictly a signing key
		"--cannot-authenticate",
		"--cannot-encrypt",
		"--userid", userid,
		"--profile", string(rfcProfile),
		"--signing-algorithm", string(signingAlgorithm),
	)
	if err != nil {
		return SqKey{}, fmt.Errorf("failed to generate signing key: %w", err)
	}

	fingerprintRe := regexp.MustCompile(`(?m)Fingerprint:\s*([a-fA-F0-9]{40,64})$`)
	fingerprint := ""
	if submatches := fingerprintRe.FindStringSubmatch(stderr); len(submatches) == 2 {
		fingerprint = strings.ToLower(submatches[1])
	} else {
		return SqKey{}, fmt.Errorf("could not find fingerprint in 'sq key generate' stderr")
	}

	subkeyRe := regexp.MustCompile(`(?m)Subkey:\s*([a-fA-F0-9]{40,64})$`)
	subkey := ""
	if submatches := subkeyRe.FindStringSubmatch(stderr); len(submatches) == 2 {
		subkey = strings.ToLower(submatches[1])
	} else {
		return SqKey{}, fmt.Errorf("could not find subkey in 'sq key generate' stderr")
	}

	var primaryID, signingID string
	switch rfcProfile {
	// https://datatracker.ietf.org/doc/html/rfc9580#section-5.5.4
	case RFC9580:
		primaryID = fingerprint[:16]
		signingID = subkey[:16]
	case RFC4880:
		primaryID = fingerprint[len(fingerprint)-16:]
		signingID = subkey[len(subkey)-16:]
	default:
		panic("invalid rfcProfile")
	}
	return SqKey{
		UserID:           userid,
		RFCProfile:       rfcProfile,
		SigningAlgorithm: signingAlgorithm,
		PrimaryKeyID:     primaryID,
		SigningKeyID:     signingID,
	}, nil
}

// ExportSigningKey returns the public key (in "armor" format)
// for the signing key with the specified Key ID.
func (r *RpmBuilderContainer) ExportSigningKey(keyid string) (string, error) {
	stdout, stderr, err := r.ExecuteCommandWithOutput(
		"sq", "cert", "export", "--cert", keyid,
	)
	if err != nil {
		return "", fmt.Errorf("failed to generate signing key: %s", stderr)
	}
	return stdout, nil
}

type RpmBuildArgs struct {
	SpecfilePath string
	RPMFormat    int // A non-zero value defines %_rpmformat <RPMFormat>
}

// BuildRpm builds an RPM and returns the path to the built .rpm file
// (which is inside the topdir passed to [NewRpmBuilderContainer]).
func (r *RpmBuilderContainer) BuildRpm(args RpmBuildArgs) (string, error) {
	cmdArgs := []string{"-bb", args.SpecfilePath}
	if args.RPMFormat != 0 {
		cmdArgs = append(cmdArgs, "--define", fmt.Sprintf("_rpmformat %d", args.RPMFormat))
	}

	stdout, _, err := r.ExecuteCommandWithOutput("rpmbuild", cmdArgs...)
	if err != nil {
		return "", fmt.Errorf("failed to build RPM from %s: %w", args.SpecfilePath, err)
	}

	re := regexp.MustCompile(`(?m)^Wrote:\s*(.*\.rpm)$`)
	submatches := re.FindStringSubmatch(stdout)
	if len(submatches) == 0 {
		return "", fmt.Errorf("could not find built RPM path in 'rpmbuild' stdout")
	}

	return submatches[1], nil
}

type RpmSignArgs struct {
	// The ID ([SqKey.PrimaryKeyID]) of the key to use for signing.
	KeyID string

	// When signing a v4 RPM, also store the sig in v3 format.
	RPMV3 bool
	// When signing a v6 RPM, also store the sig in v4 format.
	// If the RPM already has a v4 sig, this does nothing.
	RPMV4 bool
	// When signing a v4 RPM, also store the sig in v6 format.
	// If the RPM already has a v4 sig, the new one is *only* stored in the v6 format.
	RPMV6 bool
}

// SignRpm adds a signature to an RPM file.
//
// RPM signatures have various formats:
//   - sig v3: can store 0 or 1 signatures
//   - sig v4: can store 0 or 1 signatures
//   - sig v6: can store 0 to N signatures
//     --      can use PGP v6 (RFC9580), which supports PQC algorithms
//
// And a single RPM can store signatures in one or more formats:
//   - rpm v3: can use sig v3
//   - rpm v4: can use sig v3, v4 and v6 (at the same time)
//   - rpm v6: can use sig v4 and v6 (at the same time)
//
// When the 'rpm' CLI processes an RPM that has sigs in multiple formats,
// it prefers the newest format it's aware of, only falling back to the older ones
// if the newer one has none. Example:
//   - rpm 6.x: prefers sig v6, falls back to v4 if none present, then to v3
//   - rpm 4.x: prefers sig v4, falls back to v3
//     (assuming a build without RHEL-specific patches that make rpm 4.x aware of sig v6)
//
// When signing a vX RPM, it always gets a vX sig.
// The RPMV* options of [RpmSignArgs] control which *additional* sig versions to use.
//
// To add multiple v6 signatures, call this method multiple times on the same RPM file.
func (r *RpmBuilderContainer) SignRpm(path string, args RpmSignArgs) error {
	cmdArgs := []string{
		"--addsign", "--define", "_openpgp_sign sq", "--key-id", args.KeyID,
	}
	if args.RPMV3 {
		cmdArgs = append(cmdArgs, "--rpmv3")
	}
	if args.RPMV4 {
		cmdArgs = append(cmdArgs, "--rpmv4")
	}
	if args.RPMV6 {
		cmdArgs = append(cmdArgs, "--rpmv6")
	}
	cmdArgs = append(cmdArgs, path)

	err := r.ExecuteCommand("rpmsign", cmdArgs...)
	if err != nil {
		return fmt.Errorf("failed to sign RPM with key %s", args.KeyID)
	}

	return nil
}
