# OBP-Stripe Setup Guide

This guide will help you get the OBP-Stripe service running.

## Prerequisites

- Go 1.18 or later
- A Stripe account (free for testing)
- An OBP Sandbox account
- Stripe CLI (optional, for webhook testing)

## Setup Steps

### 1. Configure the .env file

The `.env` file is located in `/server/.env` and needs to be configured with:

#### A. Stripe Configuration (Required)

1. **Create a Stripe account** (if you don't have one):
   - Go to https://dashboard.stripe.com/register
   - Sign up for a free test account

2. **Get your API keys**:
   - Visit https://dashboard.stripe.com/test/apikeys
   - Copy your `Publishable key` (starts with `pk_test_`)
   - Copy your `Secret key` (starts with `sk_test_`)
   - Update these values in `.env`:
     ```bash
     STRIPE_PUBLISHABLE_KEY=pk_test_YOUR_KEY_HERE
     STRIPE_SECRET_KEY=sk_test_YOUR_KEY_HERE
     ```

3. **Create subscription products**:
   - Go to https://dashboard.stripe.com/test/products
   - Click "Add product"
   - Create a "Basic Plan" (e.g., $10/month)
   - Create a "Pro Plan" (e.g., $25/month)
   - For each product, copy the Price ID (starts with `price_`)
   - Update these values in `.env`:
     ```bash
     BASIC_PRICE_ID=price_YOUR_BASIC_PRICE_ID
     PRO_PRICE_ID=price_YOUR_PRO_PRICE_ID
     ```

4. **Setup webhook (optional, for testing webhooks)**:
   - Install Stripe CLI: https://stripe.com/docs/stripe-cli
   - Run: `stripe listen --forward-to localhost:4242/webhook`
   - Copy the webhook secret (starts with `whsec_`)
   - Update in `.env`:
     ```bash
     STRIPE_WEBHOOK_SECRET=whsec_YOUR_WEBHOOK_SECRET
     ```

#### B. OBP DirectLogin Configuration (Required)

The service needs OBP admin credentials to manage user attributes and entitlements.

**Option 1: Use existing OBP account**
If you have an OBP sandbox account:

1. Get your credentials from your OBP account
2. Create a consumer application to get a consumer_key
3. Update in `.env`:
   ```bash
   DIRECT_LOGIN_USERNAME="your_email@example.com"
   DIRECT_LOGIN_PASSWORD="your_obp_password"
   DIRECT_LOGIN_CONSUMER_KEY="your_consumer_key_here"
   ```

**Option 2: Create new OBP account**
1. Go to https://apisandbox.openbankproject.com
2. Register a new account
3. Create a consumer application
4. Update the credentials in `.env`

**Option 3: Use OBP CLI**
If you have OBP CLI installed:
```bash
obp createconsumer --name "Stripe Service" --description "Consumer for Stripe payment service"
```

#### C. OAuth2 Configuration (Already Configured ✓)

The OAuth2 settings are already configured:
- CLIENT_ID: `b86a3c7f-981c-47a7-9e60-8c2770d270e1`
- CLIENT_SECRET: `USM-DUkxQ0_iO7I1T4Vspe5nhgaGDF-j_B73TsOm2Bs`
- REDIRECT_URI: `http://localhost:4242/callback`

### 2. Install Go Dependencies

From the `server` directory:

```bash
cd server
go mod tidy
go mod vendor
```

### 3. Run the Server

```bash
go run server.go
```

The server will start on http://localhost:4242

### 4. Test the Application

Open your browser and navigate to:
- http://localhost:4242 - Main application
- http://localhost:4242/callback - OAuth callback endpoint

## Troubleshooting

### Server closes immediately
- **Cause**: Missing or incorrect .env file
- **Solution**: Ensure `.env` exists in the `server` directory with all required values

### "Could not obtain a server-side Direct Login Token"
- **Cause**: Missing or incorrect DirectLogin credentials
- **Solution**: Update `DIRECT_LOGIN_USERNAME`, `DIRECT_LOGIN_PASSWORD`, and `DIRECT_LOGIN_CONSUMER_KEY` in `.env`

### Stripe API errors
- **Cause**: Missing or incorrect Stripe keys
- **Solution**: Verify your Stripe API keys are correct and from the test mode

### Port already in use
- **Cause**: Another service is running on port 4242
- **Solution**: Stop the other service or change the port in `.env` by updating `DOMAIN`

## Development Tips

### Using the Updated Launcher Script

The `open_color_coded_development_environment` script has been updated to:
- Check for the `.env` file before starting
- Display helpful error messages if configuration is missing
- Keep the terminal open on errors so you can see what went wrong

### Quick Commands in Terminal

Once the terminal opens, you can use these commands:
- `go run server.go` - Start the server
- `go mod tidy` - Update dependencies
- `go mod vendor` - Vendor dependencies
- `go test` - Run tests

## Next Steps

1. Configure all required credentials in `.env`
2. Run the server using the launcher script or manually
3. Test the payment flow
4. Review logs for any issues

## Support

- Stripe Documentation: https://stripe.com/docs
- OBP API Documentation: https://openbankproject.com
- Stripe CLI: https://stripe.com/docs/stripe-cli
