# Invoice API testdata

The invoice model tests and `TestInvoiceFixtures_MatchEmbeddedSpec` read these synthetic JSON files.
The invoice API and command tests use their own samples.
The [pinned invoice spec](../../../iv_openapi.yaml) defines their shapes.
The fixtures use sample IDs and substitute values, including `example.test` URLs.
They are not verbatim copies of upstream examples.

## Provenance

| File | Operation | JSON schema and sample choices |
| --- | --- | --- |
| `billings_list.json` | GET `/billings` | 200 response with one `Billing` and `PaginationData`. Copy the PDF URL, operator, member and office fields from the single billing. |
| `billing_get.json` | GET `/billings/{billing_id}` | 200 `Billing` with one `BillingItem`. Include its code and timestamps. Keep price and quantity as strings. |
| `create_billing_request.json` | POST `/invoice_template_billings` | `requestBodies.BillingNewTemplateCreateRequest`. Supply a department, date and one item with numeric price and quantity. |
| `partner_get.json` | GET `/partners/{partner_id}` | 200 `Partner` with a nested `Department` and `PaymentDeadlineSetting`. See `PartnerWithDepartment`. |
| `department_get.json` | GET `/partners/{partner_id}/departments/{department_id}` | 200 `Department`. Use the same department ID as the partner fixture. |
| `item_get.json` | GET `/items/{item_id}` | 200 `Item`. See `IvItemWithoutIsDeductWithHoldingTax`. |

## Refresh

1. [Compare the old and new specs](../../../docs/api-specs.md). Follow the operation's JSON schema and local references, including array items.
2. Edit affected fixtures by hand. Keep synthetic values and the string versus number distinctions above. Update this table when the source changes.
3. From the repository root, run `go test -race -count=1 . ./internal/model/invoice ./internal/api ./cmd`.

`TestInvoiceFixtures_MatchEmbeddedSpec` checks file coverage, required fields, known keys, primitive types, arrays and string enums.
It does not validate formats, ranges or business rules.
The model tests also check how the CLI decodes and encodes the samples.
