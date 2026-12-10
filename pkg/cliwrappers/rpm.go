package cliwrappers

import (
	"errors"
	"fmt"
	"os"
	"strings"

	l "github.com/konflux-ci/konflux-build-cli/pkg/logger"
)

var rpmLog = l.Logger.WithField("logger", "RPMCli")

type RPMCliInterface interface {
	Query(RPMQueryParams) (string, error)
}

var _ RPMCliInterface = &RPMCli{}

type RPMCli struct {
	Executor CliExecutorInterface
}

func NewRPMCli(executor CliExecutorInterface) (*RPMCli, error) {
	available, err := CheckCliToolAvailable("rpm")
	if err != nil {
		return nil, err
	}
	if !available {
		return nil, errors.New("rpm CLI is not available")
	}
	return &RPMCli{Executor: executor}, nil
}

type RPMQueryParams struct {
	All         bool
	QueryFormat string
	DBPath      string
}

func (r *RPMCli) Query(params RPMQueryParams) (string, error) {
	args := []string{"-q"}
	if params.All {
		args = append(args, "-a")
	}
	if params.QueryFormat != "" {
		args = append(args, "--qf="+params.QueryFormat)
	}
	if params.DBPath != "" {
		args = append(args, "--dbpath="+params.DBPath)
	}

	cmd := Command("rpm", args...)
	// We process the stderr to guess if there was an error that should have been fatal but wasn't.
	// Some format tags also print locale-dependent output.
	// Force the C locale to make the output more predictable.
	cmd.Env = append(os.Environ(), "LC_ALL=C")

	rpmLog.Debugf("Running command: %s", shellJoin(cmd.Name, cmd.Args...))

	stdout, stderr, _, err := r.Executor.Execute(cmd)
	errLine := findErrorLine(stderr)

	if err != nil {
		rpmLog.Errorf("rpm -q failed: %s", err.Error())
		if stderr != "" {
			rpmLog.Errorf("stderr:\n%s", stderr)
		}
		if errLine != "" {
			return "", fmt.Errorf("%w; first error line: %s", err, errLine)
		}
		return "", err
	}

	// rpm -q may exit 0 even in cases where Query() absolutely shouldn't succeed,
	// e.g. for unsupported tags in QueryFormat. Fail if stderr contains any error lines.
	if errLine != "" {
		rpmLog.Error("rpm -q succeeded but printed errors, the output cannot be trusted")
		rpmLog.Errorf("stderr:\n%s", stderr)
		return "", fmt.Errorf("rpm -q succeeded but printed errors; first error line: %s", errLine)
	} else if stderr != "" {
		rpmLog.Warnf("rpm -q printed warnings, proceeding anyway")
		rpmLog.Warnf("stderr:\n%s", stderr)
	}

	return stdout, nil
}

func findErrorLine(stderr string) string {
	for line := range strings.Lines(stderr) {
		line := strings.TrimSpace(line)
		if strings.HasPrefix(line, "error:") {
			return line
		}
	}
	return ""
}
