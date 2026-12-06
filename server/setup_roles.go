package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Step 4 of /setup also helps the logged-in person get the Roles its forms need. They request the missing Roles at a bank as Entitlement Requests, with their own login, and an administrator approves them in the API Manager.
// OBP-Stripe only asks. It never grants a Role.

// SetupRoleNeed is a Role the step 4 forms need, and what for.
type SetupRoleNeed struct {
	RoleName  string
	NeededFor string
}

// setupRoleNeeds are the bank Roles the step 4 forms use.
var setupRoleNeeds = []SetupRoleNeed{
	{RoleName: "CanGetApiProduct", NeededFor: "Reading a product's attributes, to see whether it already has BILLING_SYSTEM before billing it with Stripe."},
	{RoleName: "CanCreateApiProduct", NeededFor: "Creating the demo product."},
	{RoleName: "CanCreateApiProductAttribute", NeededFor: "Giving a product BILLING_SYSTEM=stripe."},
	{RoleName: "CanUpdateApiProductAttribute", NeededFor: "Changing BILLING_SYSTEM on a product that already has it, for example from manual to stripe."},
}

// SetupRole is one needed Role, with the banks where the person holds it and where they have asked for it.
type SetupRole struct {
	RoleName    string
	NeededFor   string
	HeldAt      []string
	RequestedAt []string
}

// Entitlement is one Role a user holds.
type Entitlement struct {
	RoleName string `json:"role_name"`
	BankID   string `json:"bank_id"`
}

// EntitlementRequest is one Role a user has asked for.
type EntitlementRequest struct {
	EntitlementRequestID string `json:"entitlement_request_id"`
	RoleName             string `json:"role_name"`
	BankID               string `json:"bank_id"`
}

func (client *OBPClient) listMyEntitlements(ctx context.Context, userToken string) ([]Entitlement, error) {
	var response struct {
		List []Entitlement `json:"list"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV510+"/my/entitlements", nil, &response)
	return response.List, err
}

func (client *OBPClient) listMyEntitlementRequests(ctx context.Context, userToken string) ([]EntitlementRequest, error) {
	var response struct {
		EntitlementRequests []EntitlementRequest `json:"entitlement_requests"`
	}
	err := client.asUser(ctx, userToken, http.MethodGet, obpV510+"/my/entitlement-requests", nil, &response)
	return response.EntitlementRequests, err
}

func (client *OBPClient) createEntitlementRequest(ctx context.Context, userToken, bankID, roleName string) error {
	return client.asUser(ctx, userToken, http.MethodPost, obpV510+"/entitlement-requests",
		map[string]string{"bank_id": bankID, "role_name": roleName}, nil)
}

// roleKey identifies a Role at a bank.
func roleKey(roleName, bankID string) string {
	return roleName + "@" + bankID
}

// loadSetupRoles reads the person's Roles and Entitlement Requests, and returns the needed Roles with where each is held or requested.
func (app *App) loadSetupRoles(ctx context.Context, accessToken string) ([]SetupRole, error) {
	entitlements, err := app.obpClient.listMyEntitlements(ctx, accessToken)
	if err != nil {
		return nil, fmt.Errorf("reading your Roles failed: %w", err)
	}
	requests, err := app.obpClient.listMyEntitlementRequests(ctx, accessToken)
	if err != nil {
		return nil, fmt.Errorf("reading your Entitlement Requests failed: %w", err)
	}
	held := map[string]bool{}
	var roles []SetupRole
	for _, need := range setupRoleNeeds {
		role := SetupRole{RoleName: need.RoleName, NeededFor: need.NeededFor}
		for _, entitlement := range entitlements {
			if entitlement.RoleName == need.RoleName {
				role.HeldAt = append(role.HeldAt, entitlement.BankID)
				held[roleKey(entitlement.RoleName, entitlement.BankID)] = true
			}
		}
		for _, request := range requests {
			// A request for a Role already held is finished, whether or not OBP still lists it.
			if request.RoleName == need.RoleName && !held[roleKey(request.RoleName, request.BankID)] {
				role.RequestedAt = append(role.RequestedAt, request.BankID)
			}
		}
		sort.Strings(role.HeldAt)
		sort.Strings(role.RequestedAt)
		roles = append(roles, role)
	}
	return roles, nil
}

// handleSetupRequestRoles asks for each needed Role the person neither holds nor has asked for at the chosen bank, as Entitlement Requests with their own login.
func (app *App) handleSetupRequestRoles(writer http.ResponseWriter, request *http.Request) {
	_, accessToken, ok := app.requireLogin(writer, request)
	if !ok || !app.checkCSRF(writer, request) {
		return
	}
	bankID := strings.TrimSpace(request.PostFormValue("bank_id"))
	if bankID == "" {
		app.finishSetupForm(writer, request, "", "Choose the bank to request the Roles at.", nil)
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), 30*time.Second)
	defer cancel()
	roles, err := app.loadSetupRoles(ctx, accessToken)
	if err != nil {
		app.finishSetupForm(writer, request, "", "Requesting the Roles failed: "+err.Error(), err)
		return
	}
	var requested, alreadyThere []string
	for _, role := range roles {
		if containsString(role.HeldAt, bankID) || containsString(role.RequestedAt, bankID) {
			alreadyThere = append(alreadyThere, role.RoleName)
			continue
		}
		if err := app.obpClient.createEntitlementRequest(ctx, accessToken, bankID, role.RoleName); err != nil {
			app.finishSetupForm(writer, request, "", fmt.Sprintf("Requesting %s at %s failed: %v", role.RoleName, bankID, err), err)
			return
		}
		requested = append(requested, role.RoleName)
	}
	if len(requested) == 0 {
		app.finishSetupForm(writer, request, fmt.Sprintf("You already hold or have requested every Role needed at %s.", bankID), "", nil)
		return
	}
	log.Printf("INFO: setup: requested %s at %s", strings.Join(requested, ", "), bankID)
	notice := fmt.Sprintf("Requested %s at %s. An administrator approves them in the API Manager's Entitlement Requests page. Then use the forms below.", strings.Join(requested, ", "), bankID)
	app.finishSetupForm(writer, request, notice, "", nil)
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// missingRoleHint is added to a problem when OBP refused a form because the person lacks a Role.
func missingRoleHint(err error) string {
	if err != nil && strings.Contains(err.Error(), "OBP-20006") {
		return " Request the Role under Your Roles above."
	}
	return ""
}
