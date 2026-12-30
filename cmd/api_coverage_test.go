package cmd

import (
	"os"
	"strings"
	"testing"

	"github.com/beatinaniwa/mf-cli/internal/schema"
	"gopkg.in/yaml.v3"
)

func apiKeyPermission(t *testing.T, op yaml.Node) string {
	t.Helper()
	var operation struct {
		Security []map[string][]string
	}
	if err := op.Decode(&operation); err != nil {
		t.Fatal(err)
	}
	for _, security := range operation.Security {
		if permissions, ok := security["ApiKey"]; ok {
			if len(permissions) == 0 {
				return "チェックなし"
			}
			return strings.Join(permissions, "、")
		}
	}
	return "-"
}

func TestAPICoverage_MatchesDescribeAndCommands(t *testing.T) {
	// Cobra can find a runnable command even when it belongs to another operation.
	commands := map[string]string{
		"GET /api/v3/accounts":                                   "accounts",
		"GET /api/v3/connected_accounts":                         "connected-accounts",
		"GET /api/v3/offices":                                    "office",
		"GET /api/v3/journals":                                   "journals list",
		"POST /api/v3/journals":                                  "journals create",
		"GET /api/v3/journals/{id}":                              "journals get",
		"PUT /api/v3/journals/{id}":                              "journals update",
		"DELETE /api/v3/journals/{id}":                           "journals delete",
		"POST /api/v3/vouchers":                                  "vouchers create",
		"DELETE /api/v3/vouchers":                                "vouchers delete",
		"POST /api/v3/transactions":                              "transactions create",
		"GET /api/v3/departments":                                "departments",
		"GET /api/v3/taxes":                                      "taxes",
		"GET /api/v3/sub_accounts":                               "sub-accounts",
		"GET /api/v3/reports/trial_balance_bs":                   "reports trial-balance-bs",
		"GET /api/v3/reports/trial_balance_pl":                   "reports trial-balance-pl",
		"GET /api/v3/reports/transition_bs":                      "reports transition-bs",
		"GET /api/v3/reports/transition_pl":                      "reports transition-pl",
		"GET /api/v3/trade_partners":                             "trade-partners list",
		"POST /api/v3/trade_partners":                            "trade-partners create",
		"GET /partners":                                          "invoice-partners list",
		"GET /partners/{partner_id}":                             "invoice-partners get",
		"GET /partners/{partner_id}/departments":                 "invoice-departments list",
		"GET /partners/{partner_id}/departments/{department_id}": "invoice-departments get",
		"GET /items":                                             "invoice-items list",
		"GET /items/{item_id}":                                   "invoice-items get",
		"GET /billings":                                          "invoices list",
		"POST /invoice_template_billings":                        "invoices create",
		"GET /billings/{billing_id}":                             "invoices get",
		"PUT /billings/{billing_id}":                             "invoices update",
		"DELETE /billings/{billing_id}":                          "invoices delete",
	}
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
			var doc struct {
				Paths map[string]map[string]yaml.Node
			}
			if err := yaml.Unmarshal(data, &doc); err != nil {
				t.Fatal(err)
			}
			type entry struct{ resource, scope, permission string }
			missing := map[string]entry{}
			for _, name := range s.ListResources() {
				info, err := s.Describe(name)
				if err != nil {
					t.Fatal(err)
				}
				for _, op := range info.Operations {
					node := doc.Paths[op.Path][strings.ToLower(op.Method)]
					missing[op.Method+" "+op.Path] = entry{name, op.RequiredScope, apiKeyPermission(t, node)}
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
				if cells[6] != want.permission {
					t.Errorf("%s: API key permission = %q, want %q", key, cells[6], want.permission)
				}
				wantCommand := commands[key]
				if wantCommand == "" {
					wantCommand = "-"
				}
				if command != wantCommand {
					t.Errorf("%s: command = %q, want %q", key, command, wantCommand)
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
