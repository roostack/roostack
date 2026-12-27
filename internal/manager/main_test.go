package manager

import (
	"os"
	"testing"

	"roostack.cloud/roostack/internal/backup/restictest"
)

// recoveryKey is the password file of the tests' repositories: the same
// everywhere it can be, since restictest makes a repository once per
// password and copies it.
const recoveryKey = "the recovery key\n"

// TestMain removes restictest's template repositories after the tests.
func TestMain(m *testing.M) { os.Exit(restictest.Run(m)) }
