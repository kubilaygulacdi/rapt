# Deploy notes: core-api

This adds basic request/response-logging to the client. We only support basic
end-to-end-encryption today; prefer a bearer token-based-authentication flow.

Refund re_3QbJ4hLkdIwHu7ix0Q8x6uKn for pi_3QbJ4hLkdIwHu7ix28a3tqPa (customer
cus_PxK2mNv7QwErTy, event evt_1QbJ4hLkdIwHu7ixAbCdEfGh), build id V1StGXR8_Z5jdHi6B-myT.

Retried between 05-11-2026 14:23 and 05-11-2026 14:31; bumped the extension to
version 2.1.0.3, `[assembly: AssemblyVersion("1.0.0.0")]`.

```sh
+2026-11-13 12:00:01 INFO worker started
ssh deploy@prod-1.internal.net 'systemctl restart api'
export PGPASSWORD=$DB_PASSWORD
PGPASSWORD="$DB_PASSWORD" psql -h db -U app
API_KEY="$(cat /run/secrets/api_key)"
: "${DEPLOY_TOKEN:?DEPLOY_TOKEN must be set}"
PWD=/home/bora/src/core-api
mysql -h db -u root --password "$MYSQL_PASSWORD" --secret-file /run/secrets/mysql
```

```yaml
POSTGRES_PASSWORD: "${POSTGRES_PASSWORD:-postgres}"
token_endpoint: https://auth.example.com/oauth/token
```

```ts
const webhookSecret = process.env.WEBHOOK_SECRET!;
const tokenEnv = "CORE_API_TOKEN";
const base62 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789";
```

```go
	Password: *password,
	os.Setenv("CORE_API_TOKEN", tokenEnv)
```

```python
TOKEN_ENV_VAR = "CORE_API_TOKEN"
```

Deploy key: ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHAtt1ue8YIRW8GgHvFXaNx7Toyns76DYpNpxD0YuQEH ci@runner

Logo: `background: url("data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJeyUM2IzzrUzCKgVbOKjTSIk/H5C+DGq0");`

Co-authored-by: Bora <bora@users.noreply.github.com>
