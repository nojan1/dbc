package cli

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
)

// SQL is usually typed as one quoted argument: dbc q prod "SELECT * FROM Cu<Tab>.
// fish handles completion inside quotes natively, but cobra's bash and zsh
// scripts eval the unterminated quote and give up. We extend those scripts
// with a handler for words inside an open quote: it passes the unquoted text
// to `dbc __complete` and lets the shell insert the result inside the quote.

const bashQuotedHandler = `
# --- dbc: completion inside an open quote ("SELECT * FROM Cu<Tab>) ---
__dbc_quoted_complete() {
    local cur prev words cword
    __dbc_init_completion -n =: || return 1
    local q=${cur:0:1}
    [[ $q == '"' || $q == "'" ]] || return 1
    local body=${cur:1}
    local -a args=()
    if (( cword > 1 )); then
        eval "args=(${words[*]:1:cword-1})" 2>/dev/null || return 1
    fi
    local out line
    out=$(DBC_ACTIVE_HELP=0 "${words[0]}" __complete "${args[@]}" "$body" 2>/dev/null) || return 1
    COMPREPLY=()
    while IFS= read -r line; do
        [[ $line == :* || -z $line ]] && continue
        line=${line%%$'\t'*}
        [[ $line == "$body"* ]] && COMPREPLY+=("$line")
    done <<< "$out"
    # Stay inside the quote so the statement can be continued.
    compopt -o nospace 2>/dev/null
    return 0
}

__start_dbc_sql() {
    __dbc_quoted_complete || __start_dbc "$@"
}
`

const zshQuotedHandler = `
# --- dbc: completion inside an open quote ("SELECT * FROM Cu<Tab>) ---
__dbc_quoted_complete() {
    [[ -n ${compstate[quote]-} ]] || return 1
    local -a args comps disp
    local out line value
    args=("${(@Q)words[2,CURRENT-1]}")
    out=$(DBC_ACTIVE_HELP=0 "${words[1]}" __complete "${args[@]}" "$PREFIX" 2>/dev/null) || return 1
    # The part of the word before the last space, dot or paren is shared by
    # all candidates; show only what follows it in the menu.
    local lead=${PREFIX%%[^ .(,=]#}
    for line in "${(@f)out}"; do
        [[ $line == :* || -z $line ]] && continue
        value=${line%%$'\t'*}
        comps+=("$value")
        if [[ $line == *$'\t'* ]]; then
            disp+=("${value#$lead}  -- ${line#*$'\t'}")
        else
            disp+=("${value#$lead}")
        fi
    done
    (( ${#comps} )) || return 1
    compadd -l -S '' -d disp -- "${comps[@]}"
    return 0
}
`

func newCompletionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "completion bash|zsh|fish|powershell",
		Short: "Generate a shell completion script",
		Long: `Generate a shell completion script.

Besides commands and connection names, it completes SQL in 'dbc query'
(keywords, tables, columns, aliases) and table names in 'dbc describe' and
'dbc tables', using metadata cached by the daemon. The SQL can be typed as
one quoted argument or as separate words:

  dbc q prod "SELECT * FROM Cu<Tab>
  dbc q prod select name from Cu<Tab>

For connections with --password-cmd, tables and columns are only completed
while the connection's session is open (completion never prompts).

  bash:  source <(dbc completion bash)        (needs bash-completion)
  zsh:   dbc completion zsh > "${fpath[1]}/_dbc"
  fish:  dbc completion fish > ~/.config/fish/completions/dbc.fish

The Nix package installs these automatically.`,
		ValidArgs: []string{"bash", "zsh", "fish", "powershell"},
		Args:      cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
		RunE: func(cmd *cobra.Command, args []string) error {
			script, err := completionScript(cmd.Root(), args[0])
			if err != nil {
				return err
			}
			_, err = os.Stdout.WriteString(script)
			return err
		},
	}
}

func completionScript(root *cobra.Command, shell string) (string, error) {
	var b bytes.Buffer
	var err error
	switch shell {
	case "bash":
		err = root.GenBashCompletionV2(&b, true)
	case "zsh":
		err = root.GenZshCompletion(&b)
	case "fish":
		err = root.GenFishCompletion(&b, true)
	case "powershell":
		err = root.GenPowerShellCompletionWithDesc(&b)
	default:
		return "", fmt.Errorf("unsupported shell %q", shell)
	}
	if err != nil {
		return "", err
	}
	s := b.String()
	switch shell {
	case "bash":
		return patchScript(s, []patch{
			// Define the handler right before the registration and use it.
			{"\nif [[ $(type -t compopt) = \"builtin\" ]]; then", bashQuotedHandler + "\nif [[ $(type -t compopt) = \"builtin\" ]]; then"},
			{"complete -o default -F __start_dbc dbc", "complete -o default -F __start_dbc_sql dbc"},
			{"complete -o default -o nospace -F __start_dbc dbc", "complete -o default -o nospace -F __start_dbc_sql dbc"},
		})
	case "zsh":
		return patchScript(s, []patch{
			{"\n_dbc()\n{\n", zshQuotedHandler + "\n_dbc()\n{\n    __dbc_quoted_complete && return 0\n"},
		})
	}
	return s, nil
}

type patch struct{ old, new string }

// patchScript applies patches, failing loudly if cobra's output changed so
// that an anchor is no longer found.
func patchScript(s string, patches []patch) (string, error) {
	for _, p := range patches {
		if !strings.Contains(s, p.old) {
			return "", fmt.Errorf("completion script patch anchor not found: %q", p.old)
		}
		s = strings.Replace(s, p.old, p.new, 1)
	}
	return s, nil
}
