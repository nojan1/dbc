package cli

import (
	"strings"
	"testing"
)

// The bash and zsh scripts are cobra's output plus a patch; make sure the
// patch anchors still exist in the vendored cobra version.
func TestCompletionScripts(t *testing.T) {
	for _, sh := range []string{"bash", "zsh", "fish", "powershell"} {
		s, err := completionScript(newRoot("test"), sh)
		if err != nil {
			t.Fatalf("%s: %v", sh, err)
		}
		if sh == "bash" && (!strings.Contains(s, "__dbc_quoted_complete") || !strings.Contains(s, "-F __start_dbc_sql dbc")) {
			t.Errorf("bash script not patched")
		}
		if sh == "zsh" && !strings.Contains(s, "__dbc_quoted_complete && return 0") {
			t.Errorf("zsh script not patched")
		}
	}
}
