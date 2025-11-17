# How to Start OBP-Stripe Service

## Quick Start (TL;DR)

```bash
cd server
go run server.go
```

Then open your browser to: **http://localhost:4242**

---

## Prerequisites Check

Before starting, ensure you have:

- ✅ **Go installed** (1.18 or later)
  ```bash
  go version
  ```

- ✅ **Dependencies installed**
  ```bash
  cd server
  go mod tidy
  ```

- ✅ **.env file configured** in `server/.env`
  - Stripe API keys
  - OBP DirectLogin credentials
  - Product/Price IDs

---

## Step-by-Step Instructions

### 1. Navigate to Server Directory

```bash
cd /home/simonredfern/Documents/workspace_2024/OBP-Stripe/server
```

Or from the project root:
```bash
cd server
```

### 2. Install Dependencies (First Time Only)

```bash
go mod download
go mod tidy
```

### 3. Verify Configuration

Check that your `.env` file exists and has required values:

```bash
cat .env | grep -E "STRIPE_|DIRECT_LOGIN_|BASIC_PRICE_ID"
```

You should see:
- `STRIPE_PUBLISHABLE_KEY`
- `STRIPE_SECRET_KEY`
- `DIRECT_LOGIN_USERNAME`
- `DIRECT_LOGIN_PASSWORD`
- `DIRECT_LOGIN_CONSUMER_KEY`
- `BASIC_PRICE_ID`
- `PRO_PRICE_ID`

### 4. Start the Server

```bash
go run server.go
```

You should see output like:
```
Server starting on :4242
OBP API Base URL: https://apisandbox.openbankproject.com
Stripe keys configured
DirectLogin configured
OAuth2 configured
```

### 5. Access the Application

Open your browser to:
- **Main Page:** http://localhost:4242
- **Login Page:** http://localhost:4242/login

---

## Alternative Methods

### Method 1: Run in Background

```bash
nohup go run server.go > server.log 2>&1 &
```

Check logs:
```bash
tail -f server.log
```

Stop the server:
```bash
pkill -f "go run server.go"
```

### Method 2: Build and Run Binary

```bash
# Build
go build -o obp-stripe server.go

# Run
./obp-stripe
```

### Method 3: Using Development Script

If there's a launcher script:
```bash
./scripts/start-dev.sh
```

---

## Common Issues and Solutions

### Issue: "Address already in use"
**Error:** `listen tcp :4242: bind: address already in use`

**Solution:**
```bash
# Find what's using port 4242
lsof -i :4242

# Kill the process
kill -9 <PID>

# Or change port in .env
echo "DOMAIN=localhost:8080" >> server/.env
```

### Issue: "Could not obtain Direct Login Token"
**Error:** DirectLogin authentication failed

**Solution:**
1. Check `.env` credentials are correct
2. Verify OBP API is accessible:
   ```bash
   curl https://apisandbox.openbankproject.com/obp/v5.0.0/root
   ```
3. Update your DirectLogin credentials in `.env`

### Issue: "Stripe API error"
**Error:** Invalid API Key

**Solution:**
1. Log in to Stripe Dashboard
2. Copy your test API keys
3. Update `STRIPE_PUBLISHABLE_KEY` and `STRIPE_SECRET_KEY` in `.env`
4. Make sure you're using TEST keys (start with `pk_test_` and `sk_test_`)

### Issue: "Missing Price ID"
**Error:** Product/Price not found

**Solution:**
1. Go to Stripe Dashboard → Products
2. Create your subscription products
3. Copy the Price IDs (start with `price_`)
4. Update `BASIC_PRICE_ID` and `PRO_PRICE_ID` in `.env`

### Issue: Server crashes immediately

**Solution:**
1. Check if `.env` file exists:
   ```bash
   ls -la server/.env
   ```
2. Verify Go version:
   ```bash
   go version
   ```
3. Check for syntax errors:
   ```bash
   go build server.go
   ```

---

## Verify It's Running

### Check Server Status

```bash
# Check if process is running
ps aux | grep "server.go"

# Check if port is listening
lsof -i :4242

# Test with curl
curl http://localhost:4242
```

### Expected Responses

1. **Root endpoint** (/)
   - Should redirect to home page
   - Shows login button if not authenticated
   - Shows subscription plans if authenticated

2. **Health check** (if implemented)
   ```bash
   curl http://localhost:4242/health
   ```

---

## View with New Styling

After starting the server:

1. Open http://localhost:4242/login
   - You should see the **new OBP Portal theme**
   - Gradient background with frosted-glass effect
   - Modern teal/green buttons

2. Login with your OBP credentials

3. View the home page
   - See the new pricing cards layout
   - Modern attribute panels
   - Updated user interface

---

## Development Mode

### With Hot Reload (using air)

Install air:
```bash
go install github.com/cosmtrek/air@latest
```

Run with hot reload:
```bash
cd server
air
```

### With Verbose Logging

```bash
export DEBUG=true
go run server.go
```

---

## Production Deployment

### Build for Production

```bash
cd server
CGO_ENABLED=0 GOOS=linux go build -a -installsuffix cgo -o obp-stripe server.go
```

### Run in Production

```bash
# Set production environment variables
export STRIPE_PUBLISHABLE_KEY="pk_live_..."
export STRIPE_SECRET_KEY="sk_live_..."

# Run
./obp-stripe
```

---

## Stopping the Server

### If running in foreground
Press `Ctrl+C`

### If running in background
```bash
# Find process
ps aux | grep server.go

# Kill by PID
kill <PID>

# Or kill all
pkill -f "server.go"
```

---

## Testing the New Styling

Once the server is running:

1. **Login Page** - http://localhost:4242/login
   - Check gradient background
   - Verify frosted-glass login container
   - Test form inputs (should have teal focus state)

2. **Home Page** - http://localhost:4242
   - Verify pricing cards display
   - Check button hover effects
   - Test responsive design (resize browser)

3. **Subscription Flow**
   - Click "Select" on a plan
   - Complete Stripe checkout
   - Return to success page

---

## Quick Commands Reference

```bash
# Start server
cd server && go run server.go

# Check if running
lsof -i :4242

# View logs (if running in background)
tail -f server.log

# Stop server
pkill -f "server.go"

# Rebuild dependencies
go mod tidy

# Build binary
go build -o obp-stripe server.go

# Run binary
./obp-stripe
```

---

## Port Configuration

Default port: **4242**

To change port, edit `server/.env`:
```bash
DOMAIN=localhost:8080
```

Or set environment variable:
```bash
export PORT=8080
go run server.go
```

---

## What Runs at Startup

The server initializes:
1. **Environment variables** from `.env`
2. **Stripe client** with your API keys
3. **OBP DirectLogin** authentication
4. **OAuth2 configuration**
5. **HTTP routes** and handlers
6. **Static file server** for CSS/JS/images
7. **Template rendering** engine

---

## Next Steps After Starting

1. ✅ Verify server is running (http://localhost:4242)
2. ✅ Test login with OBP credentials
3. ✅ View new styling on all pages
4. ✅ Test subscription flow with Stripe test cards
5. ✅ Check responsive design on mobile
6. ✅ Review browser console for any errors

---

## Support

- **Setup Issues:** See `SETUP.md`
- **Styling Issues:** See `STYLING-INDEX.md`
- **Stripe Issues:** https://stripe.com/docs
- **OBP Issues:** https://openbankproject.com

---

**Ready to start? Run:** `cd server && go run server.go` 🚀
