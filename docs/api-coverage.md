# API 操作と CLI の対応

[固定した仕様と差分、更新手順](api-specs.md)に基づく一覧です。
`mf describe --api <サービス> <describe 列の値>` で、未実装の操作もオフラインで参照できます。

- 実装済みは `mf` の後に続くコマンド名を示します。引数とフラグは省略しています。対応は操作単位で、全パラメーターへの対応や実環境での成功は保証しません。
- 未実装は業務コマンドがありません。実装の有無を確定できない場合は要確認とします。
- `required_scope` は CLI が表示する OAuth スコープです。API キーでの認証は CLI の対象外です。

## accounting

[会計仕様](../mf_openapi.yaml)の `paths` は `/api/v3` を含みます。
OAuth では各操作の `security[].OAuth2` を参照します。
API キーでは別途 `security[].ApiKey` にある権限が必要です。
`GET /api/v3/accessible_offices` 以外では、API キー使用時に `office_code` も必要です。

旧基準に対する追加9操作は、`accessible-offices`、`term-settings` の各1件、`journal-rules` の4件と、`transactions` のうち `POST /api/v3/transactions` を除く3件です。
いずれも未実装です。
`transaction.read`、`journal_rule.read`、`journal_rule.write` は [AllScopes](../internal/auth/oauth.go) にも含まれません。

| HTTP メソッドとパス | describe | コマンド | 対応 | required_scope | APIキーのユーザー権限 |
|---|---|---|---|---|---|
| `GET /api/v3/accounts` | `accounts` | `accounts` | 実装済み | `mfc/accounting/accounts.read` | 設定 > 勘定科目（閲覧） |
| `GET /api/v3/connected_accounts` | `connected-accounts` | `connected-accounts` | 実装済み | `mfc/accounting/connected_account.read` | データ連携 > データ連携（閲覧） |
| `GET /api/v3/offices` | `office` | `office` | 実装済み | `mfc/accounting/offices.read` | 設定 > 事業者（閲覧） |
| `GET /api/v3/accessible_offices` | `accessible-offices` | - | 未実装 | `mfc/accounting/offices.read` | チェックなし |
| `GET /api/v3/journals` | `journals` | `journals list` | 実装済み | `mfc/accounting/journal.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `POST /api/v3/journals` | `journals` | `journals create` | 実装済み | `mfc/accounting/journal.write` | カテゴリ全般 > 仕訳（編集） |
| `DELETE /api/v3/journals/{id}` | `journals` | `journals delete` | 実装済み | `mfc/accounting/journal.write` | カテゴリ全般 > 仕訳（編集） |
| `GET /api/v3/journals/{id}` | `journals` | `journals get` | 実装済み | `mfc/accounting/journal.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `PUT /api/v3/journals/{id}` | `journals` | `journals update` | 実装済み | `mfc/accounting/journal.write` | カテゴリ全般 > 仕訳（編集） |
| `DELETE /api/v3/vouchers` | `vouchers` | `vouchers delete` | 実装済み | `mfc/accounting/voucher.write` | カテゴリ全般 > 仕訳（編集） |
| `POST /api/v3/vouchers` | `vouchers` | `vouchers create` | 実装済み | `mfc/accounting/voucher.write` | カテゴリ全般 > 仕訳（編集） |
| `GET /api/v3/transactions` | `transactions` | - | 未実装 | `mfc/accounting/transaction.read` | 自動で仕訳 > 連携サービスから入力（閲覧） |
| `POST /api/v3/transactions` | `transactions` | `transactions create` | 実装済み | `mfc/accounting/transaction.write` | 自動で仕訳 > 連携サービスから入力（編集） |
| `POST /api/v3/transactions/journalize` | `transactions` | - | 未実装 | `mfc/accounting/journal.write` | 自動で仕訳 > 連携サービスから入力（編集）、カテゴリ全般 > 仕訳（編集） |
| `PUT /api/v3/transactions/statuses` | `transactions` | - | 未実装 | `mfc/accounting/transaction.write` | 自動で仕訳 > 連携サービスから入力（編集） |
| `GET /api/v3/departments` | `departments` | `departments` | 実装済み | `mfc/accounting/departments.read` | チェックなし |
| `GET /api/v3/taxes` | `taxes` | `taxes` | 実装済み | `mfc/accounting/taxes.read` | 決算・申告 > 決算・申告（閲覧） |
| `GET /api/v3/sub_accounts` | `sub-accounts` | `sub-accounts` | 実装済み | `mfc/accounting/accounts.read` | 設定 > 勘定科目（閲覧） |
| `GET /api/v3/reports/trial_balance_bs` | `reports` | `reports trial-balance-bs` | 実装済み | `mfc/accounting/report.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `GET /api/v3/reports/trial_balance_pl` | `reports` | `reports trial-balance-pl` | 実装済み | `mfc/accounting/report.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `GET /api/v3/reports/transition_bs` | `reports` | `reports transition-bs` | 実装済み | `mfc/accounting/report.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `GET /api/v3/reports/transition_pl` | `reports` | `reports transition-pl` | 実装済み | `mfc/accounting/report.read` | 会計帳簿 > 会計帳簿（閲覧） |
| `GET /api/v3/trade_partners` | `trade-partners` | `trade-partners list` | 実装済み | `mfc/accounting/trade_partners.read` | 設定 > 取引先（閲覧） |
| `POST /api/v3/trade_partners` | `trade-partners` | `trade-partners create` | 実装済み | `mfc/accounting/trade_partners.write` | 設定 > 取引先（編集） |
| `GET /api/v3/term_settings` | `term-settings` | - | 未実装 | `mfc/accounting/offices.read` | 設定 > 事業者（閲覧） |
| `DELETE /api/v3/journal_rules` | `journal-rules` | - | 未実装 | `mfc/accounting/journal_rule.write` | 自動で仕訳 > 自動仕訳ルール（編集） |
| `GET /api/v3/journal_rules` | `journal-rules` | - | 未実装 | `mfc/accounting/journal_rule.read` | 自動で仕訳 > 自動仕訳ルール（閲覧） |
| `POST /api/v3/journal_rules` | `journal-rules` | - | 未実装 | `mfc/accounting/journal_rule.write` | 自動で仕訳 > 自動仕訳ルール（編集） |
| `PUT /api/v3/journal_rules` | `journal-rules` | - | 未実装 | `mfc/accounting/journal_rule.write` | 自動で仕訳 > 自動仕訳ルール（編集） |

## invoice

[請求書仕様](../iv_openapi.yaml)の `paths` をそのまま記載します。
HTTP リクエストでは各パスの先頭に `servers.url` の `/api/v3` が付きます。

GET は文書全体の `security[].AccessToken` を継承し、そこには `mfc/invoice/data.write` と `mfc/invoice/data.read` の両方が列挙されています。
`describe` は従来どおり GET には読み取り用の1件を表示します。
[既存の読み取りコマンド](../cmd/invoice_deps.go)はスコープの記録がある場合、どちらか一方で事前チェックを通します。
この事前チェックだけでは、各 GET に対してサーバーが要求する最小権限は確定できません。
書き込み操作は個々の `security` で `mfc/invoice/data.write` を指定しています。

| HTTP メソッドとパス | describe | コマンド | 対応 | required_scope | APIキーのユーザー権限 |
|---|---|---|---|---|---|
| `GET /office` | `invoice-office` | - | 未実装 | `mfc/invoice/data.read` | - |
| `PUT /office` | `invoice-office` | - | 未実装 | `mfc/invoice/data.write` | - |
| `PUT /office/registration_code` | `invoice-office` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /office/registration_code` | `invoice-office` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /partners` | `invoice-partners` | `invoice-partners list` | 実装済み | `mfc/invoice/data.read` | - |
| `POST /partners` | `invoice-partners` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /partners/{partner_id}` | `invoice-partners` | `invoice-partners get` | 実装済み | `mfc/invoice/data.read` | - |
| `PUT /partners/{partner_id}` | `invoice-partners` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /partners/{partner_id}` | `invoice-partners` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /partners/{partner_id}/departments` | `invoice-departments` | `invoice-departments list` | 実装済み | `mfc/invoice/data.read` | - |
| `POST /partners/{partner_id}/departments` | `invoice-departments` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /partners/{partner_id}/departments/{department_id}` | `invoice-departments` | `invoice-departments get` | 実装済み | `mfc/invoice/data.read` | - |
| `PUT /partners/{partner_id}/departments/{department_id}` | `invoice-departments` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /partners/{partner_id}/departments/{department_id}` | `invoice-departments` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /items` | `invoice-items` | `invoice-items list` | 実装済み | `mfc/invoice/data.read` | - |
| `POST /items` | `invoice-items` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /items/{item_id}` | `invoice-items` | `invoice-items get` | 実装済み | `mfc/invoice/data.read` | - |
| `PUT /items/{item_id}` | `invoice-items` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /items/{item_id}` | `invoice-items` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /billings` | `invoices` | `invoices list` | 実装済み | `mfc/invoice/data.read` | - |
| `POST /invoice_template_billings` | `invoices` | `invoices create` | 実装済み | `mfc/invoice/data.write` | - |
| `GET /billings/{billing_id}` | `invoices` | `invoices get` | 実装済み | `mfc/invoice/data.read` | - |
| `PUT /billings/{billing_id}` | `invoices` | `invoices update` | 実装済み | `mfc/invoice/data.write` | - |
| `DELETE /billings/{billing_id}` | `invoices` | `invoices delete` | 実装済み | `mfc/invoice/data.write` | - |
| `GET /billings/{billing_id}/items` | `invoices` | - | 未実装 | `mfc/invoice/data.read` | - |
| `POST /billings/{billing_id}/items` | `invoices` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /billings/{billing_id}/items/{item_id}` | `invoices` | - | 未実装 | `mfc/invoice/data.read` | - |
| `DELETE /billings/{billing_id}/items/{item_id}` | `invoices` | - | 未実装 | `mfc/invoice/data.write` | - |
| `PUT /billings/{billing_id}/payment_status` | `invoices` | - | 未実装 | `mfc/invoice/data.write` | - |
| `POST /billings/{billing_id}/posting` | `invoices` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /billings/{billing_id}/posting` | `invoices` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /quotes` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.read` | - |
| `POST /quotes` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /quotes/{quote_id}` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.read` | - |
| `PUT /quotes/{quote_id}` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /quotes/{quote_id}` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /quotes/{quote_id}/items` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.read` | - |
| `POST /quotes/{quote_id}/items` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /quotes/{quote_id}/items/{item_id}` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.read` | - |
| `DELETE /quotes/{quote_id}/items/{item_id}` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `POST /quotes/{quote_id}/posting` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `DELETE /quotes/{quote_id}/posting` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `PUT /quotes/{quote_id}/order_status` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `POST /quotes/{quote_id}/convert_to_billing` | `invoice-quotes` | - | 未実装 | `mfc/invoice/data.write` | - |
| `GET /sent_histories` | `invoice-sent-histories` | - | 未実装 | `mfc/invoice/data.read` | - |
