package cliwrappers_test

import (
	"errors"
	"testing"

	. "github.com/onsi/gomega"

	"github.com/konflux-ci/konflux-build-cli/pkg/cliwrappers"
	"github.com/konflux-ci/konflux-build-cli/testutil"
)

func setupRPMCli() (*cliwrappers.RPMCli, *mockExecutor) {
	executor := &mockExecutor{}
	rpmCli := &cliwrappers.RPMCli{Executor: executor}
	return rpmCli, executor
}

func TestRPMCli_Query(t *testing.T) {
	g := NewWithT(t)

	t.Run("should run rpm -q without optional args", func(t *testing.T) {
		rpmCli, executor := setupRPMCli()
		var capturedArgs []string
		executor.executeFunc = func(cmd cliwrappers.Cmd) (string, string, int, error) {
			g.Expect(cmd.Name).To(Equal("rpm"))
			capturedArgs = cmd.Args
			return "bash-5.2\n", "", 0, nil
		}

		stdout, err := rpmCli.Query(cliwrappers.RPMQueryParams{})

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(stdout).To(Equal("bash-5.2\n"))
		g.Expect(capturedArgs).To(Equal([]string{"-q"}))
	})

	t.Run("should pass all, query format and dbpath args", func(t *testing.T) {
		rpmCli, executor := setupRPMCli()
		var capturedArgs []string
		executor.executeFunc = func(cmd cliwrappers.Cmd) (string, string, int, error) {
			capturedArgs = cmd.Args
			return "", "", 0, nil
		}

		_, err := rpmCli.Query(cliwrappers.RPMQueryParams{
			All:         true,
			QueryFormat: "%{NAME}\\n",
			DBPath:      "/var/lib/rpm",
		})

		g.Expect(err).ToNot(HaveOccurred())
		g.Expect(capturedArgs).To(Equal([]string{
			"-q", "-a", "--qf=%{NAME}\\n", "--dbpath=/var/lib/rpm",
		}))
	})

	t.Run("should return error and log stderr when rpm fails", func(t *testing.T) {
		rpmCli, executor := setupRPMCli()
		executor.executeFunc = func(cmd cliwrappers.Cmd) (string, string, int, error) {
			return "partial", "error: cannot open Packages database", 1, errors.New("exit status 1")
		}

		var err error
		var stdout string
		logOutput := testutil.CaptureLogOutput(func() {
			stdout, err = rpmCli.Query(cliwrappers.RPMQueryParams{All: true})
		})

		g.Expect(err).To(MatchError("exit status 1; first stderr line: error: cannot open Packages database"))
		g.Expect(stdout).To(BeEmpty())
		g.Expect(logOutput).To(ContainSubstring("rpm -q failed: exit status 1"))
		g.Expect(logOutput).To(ContainSubstring("error: cannot open Packages database"))
	})

	t.Run("should return error and log stderr when rpm succeeds with non-empty stderr", func(t *testing.T) {
		rpmCli, executor := setupRPMCli()
		executor.executeFunc = func(cmd cliwrappers.Cmd) (string, string, int, error) {
			return "partial", "error: incorrect format: unknown tag: \"OPENPGP\"", 0, nil
		}

		var err error
		var stdout string
		logOutput := testutil.CaptureLogOutput(func() {
			stdout, err = rpmCli.Query(cliwrappers.RPMQueryParams{All: true})
		})

		g.Expect(err).To(MatchError(
			"rpm -q succeeded but printed errors; first stderr line: error: incorrect format: unknown tag: \"OPENPGP\""))
		g.Expect(stdout).To(BeEmpty())
		g.Expect(logOutput).To(ContainSubstring("rpm -q succeeded but printed errors, the output cannot be trusted"))
		g.Expect(logOutput).To(ContainSubstring("error: incorrect format: unknown tag: "))
	})
}
