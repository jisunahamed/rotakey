# Deal

Open **Deal** at `/admin/deal`. Use **Add provider** to connect a supplier, enter upstream credentials, and discover or add model routes. The upstream credentials remain private.

## Publish a model

1. Select a provider and open **Deal pricing**. Choose a model.
2. Enter the final supplier cost and final customer price after discounts. Each side needs a positive rate. Set unused units to zero. Rates use USD with up to six decimal places.
3. Save the rates. Enabled, verified routes with a saved price become available to the Deal key. **Withdraw model** removes the published price and stops new routing without deleting the supplier setup.
4. Use **Create Deal key**. Save the key when shown. Rotation revokes the previous Deal key immediately. Existing gateway and Business keys keep working.

## Client API

Use the usual gateway base URL and pass the Deal key as a bearer token.

```sh
curl -fsS "$ROTAKEY_URL/v1/models" -H "Authorization: Bearer $DEAL_KEY"
```

Use the returned model ID in inference requests. The catalog and individual model endpoints include the following customer pricing fields. Example values are illustrative.

```json
{
  "pricing": {
    "input_per_million_usd": 0.25,
    "output_per_million_usd": 0.8,
    "request_usd": 0
  }
}
```

The customer rate for a successful request is the per-request amount plus each token count multiplied by its respective rate and divided by one million. These are published rates. The Deal key does not create customer wallets or collect payments.

## Operations

**Deal → Requests** shows only Deal traffic. Deal has its own provider records, aliases, fallback mappings, supplier keys, logs and gateway key. Identical aliases in the regular and Deal catalogs resolve independently.

A dedicated PostgreSQL schema uses the primary schema name followed by `_deal`. Include it in database backups. The database account needs permission to create this schema on initial setup. A full database dump includes both schemas.

For the catalog endpoint and Torve integration, see [Deal catalog integration](DEAL-CATALOG-INTEGRATION.md).
