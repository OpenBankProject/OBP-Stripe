#!/bin/bash

# Test script for Stripe webhook endpoint
# This sends a test POST request to the webhook endpoint to verify it's reachable

WEBHOOK_URL="${1:-http://localhost:4242/webhook/subscriptions}"

echo "Testing webhook endpoint: $WEBHOOK_URL"
echo "=========================================="
echo ""

# Send a simple POST request
echo "Sending test POST request..."
response=$(curl -s -w "\nHTTP_STATUS:%{http_code}" -X POST "$WEBHOOK_URL" \
  -H "Content-Type: application/json" \
  -H "Stripe-Signature: test_signature" \
  -d '{
    "id": "evt_test_webhook",
    "object": "event",
    "type": "customer.created",
    "data": {
      "object": {
        "id": "cus_test_123",
        "object": "customer"
      }
    }
  }')

http_status=$(echo "$response" | grep "HTTP_STATUS" | cut -d: -f2)
body=$(echo "$response" | sed '/HTTP_STATUS/d')

echo ""
echo "Response HTTP Status: $http_status"
echo "Response Body: $body"
echo ""

if [ "$http_status" = "400" ]; then
  echo "✓ Webhook endpoint is reachable (signature verification failed as expected)"
  echo "  This means the webhook handler is working and validating signatures."
  echo ""
  echo "Next steps:"
  echo "1. Check your application logs for: 'INFO: Webhook endpoint called'"
  echo "2. You should also see: 'ERROR: Webhook - Signature verification failed'"
  echo "3. Configure Stripe to send real webhooks with proper signatures"
elif [ "$http_status" = "200" ]; then
  echo "✓ Webhook endpoint is reachable and processed the request"
  echo "  Check your application logs for details"
elif [ "$http_status" = "000" ] || [ -z "$http_status" ]; then
  echo "✗ Could not reach webhook endpoint"
  echo "  Make sure your application is running on $WEBHOOK_URL"
else
  echo "⚠ Unexpected response: HTTP $http_status"
  echo "  Check your application logs for details"
fi

echo ""
echo "To test with a different URL, run:"
echo "  ./scripts/test_webhook.sh http://your-domain:port/webhook/subscriptions"
