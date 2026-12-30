# OpenAPI の出典と更新手順

`mf describe` は [specembed.go](../specembed.go) がビルド時に埋め込んだ YAML を読みます。
ネットワーク接続やログインは不要です。
[サービス別の対応表](api-coverage.md)で業務コマンドの有無と必要な権限を確認できます。

## 固定した原本

取得日は日本時間です。
各 YAML の先頭5行は出典、取得日、`info.version`、原本の SHA-256 と計算範囲です。
6行目以降は取得したバイト列を改行も含めてそのまま埋め込みます。

| サービス | 公式配布元 | 取得日 | info.version | 原本 SHA-256 |
|---|---|---|---|---|
| 会計 | [OpenAPI](https://developers.api-accounting.moneyforward.com/v3/openapi.yaml) | 2026-12-28 | V3 | `fc42f962a77f4b497037854ffc37d019e90222de82650da8bf823c576ac6d31c` |
| 請求書 | [OpenAPI](https://invoice.moneyforward.com/docs/api/v3/reference/iv_web_api.yaml) | 2026-12-28 | 3.6.0 | `2066f884b5617449e35c1d9579f79bf56a13de81373dc29c22e5c63b1a7778d5` |

[会計リファレンス](https://developers.api-accounting.moneyforward.com/)のダウンロード先を使用しました。
ページ内の `__redoc_state.spec.data` と配布 YAML は構造が一致しました。
HTML 全体の SHA-256 は `713bf5941220c3582e278927080f9f453819d0b0a231702c19498b18e07ae85e` です。
ページの装飾や JavaScript の変更でもこの値は変わります。

## [Issue #2](https://github.com/yutaro1985/mf-cli/issues/2) の基準との比較

旧基準 `bbcec32c66a13d8f5a950698720e8d4449752baf` と更新前の main `40f36081c71a6de7d096529d12ca7e596284dddc` の両 YAML と fixture は同一です。
会計の旧ファイルはヘッダーがなく、ファイル全体の SHA-256 は `7e68d7d7c939e5ab7560b9451069c953863d61e5363c3a5ca4490c7b063efd28` です。
当時の会計原本と加工の有無は遡って確定できません。
請求書は2026-05-08取得の原本に5行を付加してあり、本文の SHA-256 は `28914fc04aad8853631ae04dee4db293c02580ec244a16d6ef00d41303152f81` と一致しました。

### 会計

`info.version` は `3.0.0` から `V3`、操作は20件から29件、`components.schemas` は78件から112件に増えました。
操作とスキーマの削除はありません。

| 追加された操作（共通の `/api/v3` を省略） | 内容 |
|---|---|
| `GET /transactions` | 明細の一覧 |
| `POST /transactions/journalize` | 明細から仕訳を作成 |
| `PUT /transactions/statuses` | 明細の状態を更新。クエリの `to` が必須 |
| `GET /journal_rules` | 自動仕訳ルールの一覧 |
| `POST /journal_rules` | 自動仕訳ルールを作成 |
| `PUT /journal_rules` | 自動仕訳ルールを更新 |
| `DELETE /journal_rules` | 自動仕訳ルールを削除 |
| `GET /term_settings` | 会計年度の設定を取得 |
| `GET /accessible_offices` | 利用可能な事業者の一覧 |

既存20操作すべてに API キー用の権限と `office_code` が加わりました。
既存の OAuth スコープは変わりません。
仕訳一覧には `transaction_ids` が加わり、試算表では `journal_types` 省略時に両種別を含むと明記されました。
仕訳更新では省略した入力項目も上書きされ、削除時には関連明細が対象外になると説明されています。
仕訳の作成・更新、証憑の作成・削除、明細と取引先の作成には 415 応答、証憑作成には 413 応答も追加されています。

新規34スキーマは明細・自動仕訳ルール・会計年度・事業者一覧・連携サービス・エラー応答に関するものです。
下記の比較コマンドで名前を列挙できます。
既存13スキーマの変更と JSON への影響は次のとおりです。

| スキーマ | 変更と影響 |
|---|---|
| `Office`, `AccountingPeriod` | `is_manufacturing` が必須になり、`employee_count`、`is_real_estate`、`pl_name_value_display_option` を追加。会計年度の `fiscal_year` は非 null と明記 |
| `ConnectedAccount` | `account_id`、`sub_account_id`、`is_manual`、`last_synced_time`、`retrieval_status`、`service_category_code`、`connected_sub_accounts` が必須。必須でも null を許す項目あり |
| `JournalItem`, `JournalLineDetails`, `CRUDJournalLineDetails` | `transaction_id` を追加。応答の `invoice_kind` に控除率70%と30%を追加。入力側の列挙値も拡張 |
| `PostTradePartnersRequest_trade_partners_inner` | `search_key`、`invoice_registration_number`、`corporate_number`、`available` の `nullable` と `x-omitempty` が削除。既存の入力モデルは nil の場合に省略 |
| `Error`, `Error403` | `unsupported_media_type` と事業者・権限・規約関連のエラーコード、メッセージを追加 |
| `GetJournalsResponse`, `CRUDJournalResponse`, `ConnectedAccountsResponse`, `ErrorResponse` | 例のみ変更 |

### 請求書

`info.version` は `3.6.0` のままですが、原本のハッシュも構造も変わりました。
45操作のメソッドとパス、認可、`components.schemas` の11件に変更はありません。
全45操作の `operationId` が変更され、`info.summary` が削除されました。
`GET /quotes/{quote_id}` の説明は作成から取得に修正されています。

請求書と見積書の各4操作で、メールの送信予約や送信中などに関する 422 応答が追加されました。
対象は本体の PUT と DELETE、品目の POST と DELETE です。
既存コマンドでは `invoices update` と `invoices delete` が該当します。

`components.requestBodies` は15件中10件で入力スキーマが変わりました。

| 定義 | 変更と影響 |
|---|---|
| `ItemCreateRequest`, `ItemUpdateRequest`, `BillingNewTemplateCreateRequest`, `BillingItemAttachRequest`, `QuoteCreateRequest`, `QuoteItemAttachRequest` | `price` と `quantity` の上下限が区切り文字入りの文字列から数値（±10000000000）に変更。値の型は引き続き number。既存の `invoices create` は数値を `json.Number` で扱う |
| `OfficeUpdateRequest`, `PartnerCreateRequest`, `DepartmentCreateRequest`, `DepartmentUpdateRequest` | 電話番号と事業者の FAX 番号のパターン末尾で空白の指定が `\s*+` から `\s*` に変更。該当操作の業務コマンドは未実装 |

一覧の `Billing` と詳細の `BillingItem` に不足していた必須項目を合成値で補っています。
金額・数量は応答では文字列、作成リクエストでは数値のままです。

### CLI 出力への影響

業務コマンドのリクエスト生成と JSON 出力処理は変更していません。
通常の JSON 出力にはサーバーが返す追加フィールドも含まれるため、未知のキーや列挙値を拒否する利用側は確認が必要です。
`--fields` は指定したフィールドを選び、テーブル表示は既存の列を使います。

`describe` は JSON のキーと型、既存のリソース名、請求書のパス表記を維持します。
請求書の既存20操作は [invoiceOperationNames](../internal/schema/schema.go) で従来の `name` を維持します。
たとえば公式の `getBillings` は `get-billings` と表示します。
新たに表示する25操作は公式の `operationId` をそのまま使います。
更新前後で、請求書の既存20操作の JSON は同一です。
会計の既存20操作はパラメーター、うち2操作は説明文も変わります。
`--list` の件数、操作・パラメーターの件数や並び、説明文は変わります。
たとえば `transactions` は先頭に GET が加わります。
配列の位置に依存せず、メソッドとパスで対象を選びます。

## 更新方法

リポジトリのルートで Bash、curl、shasum、[yq v4](https://github.com/mikefarah/yq)、jq、Go を使います。
以下は同じシェルで順番に実行します。

### 1. 匿名で取得する

配布元でエラーが出た場合は更新を止めます。
`info.version` が変わらなくても、上表と原本のハッシュを比較します。

```bash
set -euo pipefail
tmp=$(mktemp -d)
accounting=https://developers.api-accounting.moneyforward.com/v3/openapi.yaml
invoice=https://invoice.moneyforward.com/docs/api/v3/reference/iv_web_api.yaml
curl -qfsS --proto '=https' "$accounting" -o "$tmp/mf.yaml"
curl -qfsS --proto '=https' "$invoice" -o "$tmp/iv.yaml"
retrieved=$(TZ=Asia/Tokyo date +%F)
shasum -a 256 "$tmp/mf.yaml" "$tmp/iv.yaml"
for service in mf iv; do
  yq -o=json '.' "$tmp/$service.yaml" | jq -e '
    .openapi and .info.version and (.paths | length > 0) and (.components.schemas | length > 0)'
done
```

会計のダウンロード先とリファレンスの一致も確認できます。
埋め込み形式が変わった場合は取得元を再確認します。
HTML 内の JavaScript は実行しません。

```bash
curl -qfsS --proto '=https' https://developers.api-accounting.moneyforward.com/ -o "$tmp/index.html"
shasum -a 256 "$tmp/index.html"
grep -q 'href="/v3/openapi.yaml"' "$tmp/index.html"
sed -n 's/^[[:space:]]*const __redoc_state = \(.*\);[[:space:]]*$/\1/p' "$tmp/index.html" |
  jq -S -e '.spec.data' > "$tmp/redoc.json"
yq -o=json '.' "$tmp/mf.yaml" | jq -S . | cmp - "$tmp/redoc.json"
```

### 2. 構造を比較する

今回の比較を再現するには、下の `base` を `40f36081c71a6de7d096529d12ca7e596284dddc` または `bbcec32c66a13d8f5a950698720e8d4449752baf` にします。
過去の固定版をオフラインで使う場合は、取得の代わりに `tmp=$(mktemp -d)` を実行し、`tail -n +6 mf_openapi.yaml > "$tmp/mf.yaml"` と `tail -n +6 iv_openapi.yaml > "$tmp/iv.yaml"` で原本を取り出します。

```bash
base=HEAD
for service in mf iv; do
  file="${service}_openapi.yaml"
  git show "$base:$file" > "$tmp/$service.old"
  yq -o=json '.' "$tmp/$service.old" | jq -S . > "$tmp/$service.old.json"
  yq -o=json '.' "$tmp/$service.yaml" | jq -S . > "$tmp/$service.new.json"
  jq -s '
    def ops: [.paths | to_entries[] | .key as $p | .value | to_entries[]
      | select(.key | test("^(get|post|put|patch|delete|options|head|trace)$"))
      | {key: ((.key | ascii_upcase) + " " + $p), value}] | from_entries;
    def delta($a; $b):
      {before: ($a|length), after: ($b|length),
       added: (($b|keys)-($a|keys)), removed: (($a|keys)-($b|keys)),
       changed: [($a|keys[]) as $k | select(($b|has($k)) and $a[$k]!=$b[$k]) | $k]};
    .[0] as $old | .[1] as $new |
    {version: [.[]|.info.version], operations: delta($old|ops; $new|ops),
     schemas: delta($old.components.schemas; $new.components.schemas),
     bodies: delta($old.components.requestBodies // {}; $new.components.requestBodies // {})}
  ' "$tmp/$service.old.json" "$tmp/$service.new.json"
  diff -u "$tmp/$service.old.json" "$tmp/$service.new.json" > "$tmp/$service.diff" || test "$?" -eq 1
done
```

`changed` は各定義を直接比較した結果です。
参照先だけが変わる場合もあるので、`$tmp/mf.diff` と `$tmp/iv.diff` でパス共通のパラメーター、認可、参照先、例も確認します。
ハッシュだけが変わった場合はコメントや空白も含めた原文を比較します。

### 3. 変更した仕様を差し替える

```bash
for service in mf iv; do
  body="$tmp/$service.yaml"
  hash=$(shasum -a 256 "$body" | cut -d ' ' -f 1)
  version=$(yq -r '.info.version' "$body")
  if test "$service" = mf; then source_url=$accounting; else source_url=$invoice; fi
  {
    printf '# Source: %s\n# Retrieved: %s\n# info.version: %s\n' "$source_url" "$retrieved" "$version"
    printf '# Upstream SHA-256: %s\n' "$hash"
    printf '%s\n' '#   (computed on the upstream YAML body before this header was prepended)'
    cat "$body"
  } > "$tmp/${service}_openapi.yaml"
done
```

出典と差分を確認し、原本が変わったサービスだけを `cp "$tmp/mf_openapi.yaml" mf_openapi.yaml` または `cp "$tmp/iv_openapi.yaml" iv_openapi.yaml` で更新します。
同じ版番号での変更も取得日とハッシュを記録します。

### 4. 操作と fixture を確認する

1. `go test -race -count=1 . ./cmd` で `missing from describe` と `missing from docs/api-coverage.md` を確認します。
2. 新規パスを [リソース定義](../internal/schema/schema.go) に対応させます。既存の `operationId` が変わったら `describe` の `name` との対応を確認します。新しいリソースを加えたら一覧のテストも確認します。
3. [対応表](api-coverage.md)にメソッドとパスごとに1行を用意します。[コマンド](../cmd)と [HTTP クライアント](../internal/api)の両方をたどり、実装の有無と権限を記載します。テストでコマンド名を照合しても、送信先やサーバー側の認可までは確認できません。
4. [fixture の由来と確認方法](../internal/api/testdata/README.md)に沿ってサンプルを更新します。認証情報や実データは使いません。
5. CLI を再ビルドして、追加した操作をオフラインで確認します。

```bash
go build -o "$tmp/mf" .
"$tmp/mf" describe --api accounting --list
"$tmp/mf" describe --api accounting transactions
"$tmp/mf" describe --api invoice --list
"$tmp/mf" describe --api invoice invoices
make test
make lint
go vet ./...
git diff --check
```
