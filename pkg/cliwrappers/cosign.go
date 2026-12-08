package cliwrappers

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/konflux-ci/konflux-build-cli/pkg/logger"
)

var cosignLog = logger.Logger.WithField("logger", "CosignCli")

type CosignCliInterface interface {
	Sign(args *CosignSignArgs, dockerConfigDir string) error
	Initialize(args *CosignInitializeArgs) error
	DownloadSBOM(args *CosignDownloadSBOMArgs, dockerConfigDir string) (string, error)
}

var _ CosignCliInterface = &CosignCli{}

type CosignCli struct {
	Executor CliExecutorInterface
}

func NewCosignCli(executor CliExecutorInterface) (*CosignCli, error) {
	cliAvailable, err := CheckCliToolAvailable("cosign")
	if err != nil {
		return nil, err
	}
	if !cliAvailable {
		return nil, errors.New("cosign CLI is not available")
	}

	return &CosignCli{Executor: executor}, nil
}

// MissingSBOMMessage is what cosign reports for an image that has no SBOM
// attached. It covers a single manifest and an image index alike, the latter
// adding " index" to the end.
const MissingSBOMMessage = "no SBOM found attached to image"

type CosignDownloadSBOMArgs struct {
	Image       string
	MaxAttempts int
}

// DownloadSBOM returns the SBOM attached to an image, as it is published.
func (cc *CosignCli) DownloadSBOM(args *CosignDownloadSBOMArgs, dockerConfigDir string) (string, error) {
	if args.Image == "" {
		return "", errors.New("no image to download the SBOM of")
	}

	cmdArgs := []string{"download", "sbom", args.Image}

	cmdEnv := os.Environ()
	if dockerConfigDir != "" {
		cmdEnv = append(cmdEnv, "DOCKER_CONFIG="+dockerConfigDir)
	}

	// An SBOM is far too large to log.
	cmd := Cmd{Name: "cosign", Args: cmdArgs, Env: cmdEnv, LogOutput: false}

	cosignLog.Debugf("Running command:\n%s", shellJoin(cmd.Name, cmd.Args...))
	retryer := NewRetryer(func() (string, string, int, error) {
		return cc.Executor.Execute(cmd)
	}).WithImageRegistryPreset().
		StopIfOutputContains("unauthorized").
		// An image with no SBOM attached is a verdict, not a blip.
		StopIfOutputContains(MissingSBOMMessage)
	if args.MaxAttempts > 0 {
		retryer.MaxAttempts = args.MaxAttempts
	}

	stdout, stderr, _, err := retryer.Run()
	if err != nil {
		cosignLog.Errorf("cosign download sbom failed: %s", err.Error())
		if stderr != "" {
			cosignLog.Errorf("[stderr]\n%s", stderr)
		}
		return "", fmt.Errorf("%w: %s", err, stderr)
	}

	return stdout, nil
}

type CosignSignArgs struct {
	Image         string
	RekorURL      string
	FulcioURL     string
	OIDCIssuer    string
	OIDCTokenPath string
}

func (cc *CosignCli) Sign(args *CosignSignArgs, dockerConfigDir string) error {
	cmdArgs := []string{
		"sign",
		args.Image,
		"--yes",
		// Specifying service URLs is deprecated.
		// To use them, we need to explicitly disable the signing config file.
		"--use-signing-config=false",
	}

	if args.RekorURL != "" {
		cmdArgs = append(cmdArgs, "--rekor-url", args.RekorURL)
	}
	if args.FulcioURL != "" {
		cmdArgs = append(cmdArgs, "--fulcio-url", args.FulcioURL)
	}
	if args.OIDCIssuer != "" {
		cmdArgs = append(cmdArgs, "--oidc-issuer", args.OIDCIssuer)
	}

	cmdEnv := os.Environ()
	if args.OIDCTokenPath != "" {
		oidcToken, err := os.ReadFile(args.OIDCTokenPath)
		if err != nil {
			return err
		}
		cmdEnv = append(cmdEnv, "SIGSTORE_ID_TOKEN="+strings.TrimSpace(string(oidcToken)))
	}
	if dockerConfigDir != "" {
		cmdEnv = append(cmdEnv, "DOCKER_CONFIG="+dockerConfigDir)
	}

	cmd := Cmd{Name: "cosign", Args: cmdArgs, Env: cmdEnv, LogOutput: true}

	cosignLog.Debugf("Running command:\n%s", shellJoin(cmd.Name, cmd.Args...))
	retryer := NewRetryer(func() (string, string, int, error) {
		return cc.Executor.Execute(cmd)
	})

	_, stderr, _, err := retryer.Run()
	if err != nil {
		cosignLog.Errorf("cosign sign failed: %s", err.Error())
		if stderr != "" {
			cosignLog.Errorf("[stderr]\n%s", stderr)
		}
		return err
	}
	return nil
}

type CosignInitializeArgs struct {
	Root   string
	Mirror string
}

func (cc *CosignCli) Initialize(args *CosignInitializeArgs) error {
	cmdArgs := []string{"initialize"}

	if args.Root != "" {
		cmdArgs = append(cmdArgs, "--root", args.Root)
	}
	if args.Mirror != "" {
		cmdArgs = append(cmdArgs, "--mirror", args.Mirror)
	}

	cmd := Cmd{Name: "cosign", Args: cmdArgs, LogOutput: true}
	cosignLog.Debugf("Running command:\n%s", shellJoin(cmd.Name, cmd.Args...))
	retryer := NewRetryer(func() (string, string, int, error) {
		return cc.Executor.Execute(cmd)
	})

	_, stderr, _, err := retryer.Run()
	if err != nil {
		cosignLog.Errorf("cosign initialize failed: %s", err.Error())
		if stderr != "" {
			cosignLog.Errorf("[stderr]\n%s", stderr)
		}
		return err
	}
	return nil
}
