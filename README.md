# OBP-Stripe

OBP-Stripe takes card payments for OBP API Products through Stripe.

An API Product is a plan: which endpoints it covers, how many calls, and the monthly price. A developer subscribes one of their applications (Consumers) to an API Product in the OBP Portal. If the product's `BILLING_SYSTEM` attribute is `stripe`, the subscription starts as `requested`, and the Portal sends the developer to OBP-Stripe to pay. From then on OBP-Stripe keeps the subscription's status in OBP-API in step with Stripe. OBP-API grants and removes access on each status. OBP-Stripe never grants a Role or Scope itself.

| In Stripe | API Product Subscription status |
|---|---|
| paid (`active`, `trialing`) | `active` (from `requested` or `past_due`) |
| a payment failed and Stripe is retrying (`past_due`) | `past_due`: access continues while Stripe retries |
| Stripe has stopped retrying (`unpaid`) | `suspended` |
| ended (`canceled`, `incomplete_expired`) | `cancelled` |

A subscription cancelled or deleted in OBP (for example by the developer in the Portal) is cancelled in Stripe at once, so nobody pays for access they no longer have. OBP-Stripe never reinstates a `suspended` subscription: a bank administrator may have suspended it, so only they lift it.

See `docs/API_PRODUCT_SUBSCRIPTION_PLAN.md` in OBP-API for the whole design.

## How it works

- **Products and prices.** OBP-API is the source of truth. Every 5 minutes, and at each checkout, OBP-Stripe reads the API Products with `BILLING_SYSTEM=stripe`. For each one, it makes sure Stripe has a monthly Price with the product's `monthly_subscription_amount` and `monthly_subscription_currency`, under the lookup key `BANK_ID:API_PRODUCT_CODE`. When the price changes in OBP, OBP-Stripe creates a new Stripe Price and archives the old one. Existing Stripe subscriptions keep the price they started on.
- **Checkout.** The Portal sends the developer to `/checkout?api_product_subscription_id=…`. The developer logs in with their OBP account. OBP-Stripe checks through `GET /obp/v7.0.0/my/api-product-subscriptions/ID` that the subscription belongs to one of their applications and is still `requested`, then starts a Stripe Checkout. The subscription's ID, bank, product, consumer and user go into the Stripe metadata.
- **Webhooks.** Stripe sends events to `/webhook/subscriptions`. OBP-Stripe reads the Stripe subscription again and applies its current state, so events that arrive twice or out of order do no harm.
- **Sync.** Every 5 minutes OBP-Stripe also goes through the Stripe subscriptions that are live or ended in the last 40 days. This catches anything a missed webhook left out of step, and applies cancellations made in OBP.
- **Customer.** A person's Stripe customer is kept in their non-personal user attribute `STRIPE_CUSTOMER_ID`, so one customer pays for all their subscriptions. The Stripe subscription is recorded on the API Product Subscription as the attribute `STRIPE_SUBSCRIPTION_ID`.
- **Billing page.** Logged-in people see their paid subscriptions at `/`, and open Stripe's billing page there to change their card, download invoices or cancel.

## OBP-Stripe is a Platform App

OBP-Stripe calls OBP-API as itself, with a client credentials token of its own Consumer. It needs no administrator's password. At startup and every 5 minutes it declares the Scopes it needs with `PUT /obp/v7.0.0/consumers/current/platform-app`:

| Scope | Where | What for |
|---|---|---|
| `CanGetNonPersonalUserAttributes` | system | reading the payer's `STRIPE_CUSTOMER_ID` |
| `CanCreateNonPersonalUserAttribute` | system | recording the payer's `STRIPE_CUSTOMER_ID` |
| `CanGetApiProductSubscriptionAtOneBank` | each bank with a product billed by Stripe | reading subscriptions |
| `CanUpdateApiProductSubscriptionStatusAtOneBank` | each bank with a product billed by Stripe | setting the status |
| `CanCreateApiProductSubscriptionAttributeAtOneBank` | each bank with a product billed by Stripe | recording `STRIPE_SUBSCRIPTION_ID` |
| `CanGetApiProduct` (optional) | each bank with API Products | only if `apiOptions.getApiProductsIsPublic=false` |

To set it up:

1. Create a Consumer for OBP-Stripe in OBP. Its redirect URL is `DOMAIN/callback`. People log in through it, and OBP-Stripe gets its own token through it.
2. Start OBP-Stripe. Open `/status`. It shows the Consumer's consumer_id, and says that the Consumer is not a Platform App yet.
3. An OBP administrator marks the Consumer as a Platform App (`POST /obp/v7.0.0/management/platform-apps`, Role `CanCreatePlatformApp`), for example in the API Manager.
4. Within 5 minutes OBP-Stripe declares its Scopes. The administrator grants them to the Consumer, and `/status` shows which ones are held.
5. In Stripe, add a webhook endpoint `DOMAIN/webhook/subscriptions` with the events `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.paid` and `invoice.payment_failed`. Put its signing secret in `STRIPE_WEBHOOK_SECRET`. Turn on the customer portal in Stripe's billing settings.
6. Give the API Products to be paid for by card the attribute `BILLING_SYSTEM=stripe`, a `monthly_subscription_amount` above zero and a `monthly_subscription_currency`.
7. Set the Portal's `PUBLIC_SUBSCRIPTIONS_URL` to OBP-Stripe's `DOMAIN`.

## Settings

Every setting is an environment variable. See `.env.example`.

| Variable | Secret | |
|---|---|---|
| `DOMAIN` | no | Public base URL of OBP-Stripe |
| `LISTEN_ADDR` | no | Address to listen on; `:4242` if not set |
| `API_HOST` | no | Base URL of OBP-API |
| `OAUTH_AUTH_URL`, `OAUTH_TOKEN_URL` | no | OBP-OIDC's authorisation and token endpoints |
| `OAUTH_CLIENT_ID`, `OAUTH_CLIENT_SECRET` | yes | OBP-Stripe's Consumer |
| `STRIPE_SECRET_KEY` | yes | Stripe secret key |
| `STRIPE_WEBHOOK_SECRET` | yes | Signing secret of the Stripe webhook endpoint |
| `SESSION_SECRET` | yes | At least 32 characters, the same on every replica |

OBP-Stripe refuses to start if a required setting is missing or contains a space or `#`. That is usually an inline comment in a `.env` file, which dotenv loaders keep as part of the value.

## Running locally

```bash
cp .env.example server/.env   # and fill it in
cd server
go run .
```

To receive Stripe webhooks locally: `stripe listen --forward-to localhost:4242/webhook/subscriptions`, and use the `whsec_…` it prints as `STRIPE_WEBHOOK_SECRET`.

Tests: `cd server && go test ./...`

## Kubernetes

```bash
docker build -t YOUR_REGISTRY/obp-stripe:2.0.0 .
kubectl create secret generic obp-stripe --from-literal=...   # see k8s/secret.example.yaml
kubectl apply -k k8s/                                          # after editing k8s/configmap.yaml and the image
```

- The image is a single static binary on `distroless/static` running as non-root, with a read-only root file system. Templates and styles are built into the binary.
- `/healthz` is for the readiness and liveness probes. `/status` and `/status.json` show the Platform App, the products and the last sync, never a secret.
- More than one replica is fine. Sessions live in an encrypted cookie, so every replica needs the same `SESSION_SECRET`. Every sync step is safe to repeat.
- OBP-Stripe must be reachable from the internet over https, for Stripe's webhooks and for people coming back from Stripe and from the login server. `k8s/ingress.example.yaml` is an example.
- On SIGTERM it stops taking new requests and finishes those in progress within 20 seconds.

## Pages

| Path | |
|---|---|
| `GET /` | the person's paid subscriptions and the billing button |
| `GET /checkout?api_product_subscription_id=…` | confirm, then `POST /checkout` goes to Stripe Checkout |
| `GET /success`, `GET /canceled` | where Stripe sends people back |
| `POST /customer-portal` | Stripe's billing page |
| `POST /webhook/subscriptions` | Stripe webhooks |
| `GET /login`, `GET /callback`, `POST /logout` | login with OBP-OIDC |
| `GET /status`, `GET /status.json`, `GET /healthz` | for operators |
