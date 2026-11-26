package cliwrappers

import (
	"errors"
	"fmt"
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
	rpmLog.Debugf("Running command: %s", shellJoin(cmd.Name, cmd.Args...))

	stdout, stderr, _, err := r.Executor.Execute(cmd)
	if err != nil {
		rpmLog.Errorf("rpm -q failed: %s", err.Error())
		if stderr != "" {
			rpmLog.Errorf("stderr:\n%s", stderr)
		}
		return "", addStderrLine(err, stderr)
	}

	// rpm -q may exit 0 even in cases where Query() absolutely shouldn't succeed,
	// e.g. for unsupported tags in QueryFormat. Treat any non-empty stderr as a fatal error.
	if stderr != "" {
		rpmLog.Error("rpm -q succeeded but printed errors, the output cannot be trusted")
		rpmLog.Errorf("stderr:\n%s", stderr)
		err = fmt.Errorf("rpm -q succeeded but printed errors")
		return "", addStderrLine(err, stderr)
	}

	return stdout, nil
}

func addStderrLine(err error, stderr string) error {
	for line := range strings.Lines(stderr) {
		line := strings.TrimSpace(line)
		if line != "" {
			return fmt.Errorf("%w; first stderr line: %s", err, line)
		}
	}
	return err
}
