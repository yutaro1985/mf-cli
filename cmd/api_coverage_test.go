package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/beatinaniwa/mf-cli/internal/schema"
)

func TestAPICoverage_MatchesDescribeAndCommands(t *testing.T) {
	table, err := os.ReadFile("../docs/api-coverage.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		api, file string
		parse     func([]byte) (*schema.Schema, error)
	}{
		{"accounting", "../mf_openapi.yaml", schema.NewAccounting},
		{"invoice", "../iv_openapi.yaml", schema.NewInvoice},
	} {
		t.Run(tc.api, func(t *testing.T) {
			data, err := os.ReadFile(tc.file)
			if err != nil {
				t.Fatal(err)
			}
			s, err := tc.parse(data)
			if err != nil {
				t.Fatal(err)
			}
			type entry struct{ resource, scope string }
			missing := map[string]entry{}
			for _, name := range s.ListResources() {
				info, err := s.Describe(name)
				if err != nil {
					t.Fatal(err)
				}
				for _, op := range info.Operations {
					missing[op.Method+" "+op.Path] = entry{name, op.RequiredScope}
				}
			}

			_, section, _ := strings.Cut(string(table), "## "+tc.api+"\n")
			section, _, _ = strings.Cut(section, "\n## ")
			for line := range strings.Lines(section) {
				if !strings.HasPrefix(line, "| `") {
					continue
				}
				cells := strings.Split(strings.TrimSpace(line), "|")
				if len(cells) != 8 {
					t.Fatalf("malformed operation row: %s", line)
				}
				for i := range cells {
					cells[i] = strings.Trim(cells[i], " `")
				}
				key, resource, command, status, scope := cells[1], cells[2], cells[3], cells[4], cells[5]
				want, ok := missing[key]
				if !ok {
					t.Errorf("duplicate or unknown operation: %s", key)
					continue
				}
				delete(missing, key)
				if resource != want.resource || scope != want.scope {
					t.Errorf("%s: want %s, %s", key, want.resource, want.scope)
				}
				switch status {
				case "実装済み":
					cmd, rest, err := rootCmd.Find(strings.Fields(command))
					if err != nil || len(rest) != 0 || !cmd.Runnable() || cmd.CommandPath() != "mf "+command {
						t.Errorf("%s: unknown command %q", key, command)
					}
				case "未実装", "要確認":
					if command != "-" {
						t.Errorf("%s: unexpected command %q for %s", key, command, status)
					}
				default:
					t.Errorf("%s: unknown status %q", key, status)
				}
			}
			for key := range missing {
				t.Errorf("missing from docs/api-coverage.md: %s", key)
			}
		})
	}
}
