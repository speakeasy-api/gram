package mcpconnectionhealth

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	gen "github.com/speakeasy-api/gram/server/gen/mcp_connection_health"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionattempts/problems"
	"github.com/speakeasy-api/gram/server/internal/mcpconnectionhealth/repo"
	"github.com/speakeasy-api/gram/server/internal/oops"
	"github.com/speakeasy-api/gram/server/internal/testenv"
)

func TestProblemText_EachRule(t *testing.T) {
	t.Parallel()
	linear, github, notion, linearCopy := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	n := names{
		servers: map[string][]repo.ListServerNamesRow{
			linear.String():     {{ID: linear, Name: "Linear", Kind: "mcp"}},
			github.String():     {{ID: github, Name: "GitHub", Kind: "mcp"}},
			notion.String():     {{ID: notion, Name: "Notion", Kind: "mcp"}},
			linearCopy.String(): {{ID: linearCopy, Name: "Linear", Kind: "mcp"}},
		},
		people: map[string]person{"dana": {name: "Dana Reyes", email: ""}},
	}
	ep := func(subject string, server uuid.UUID, part mcpconnectionattempts.Part, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{
			SubjectURN: subject, ServerKind: "mcp", ServerID: server.String(), Part: part, Reason: reason.String(), OpeningReason: reason.String(),
		}}
	}
	admin := func(code mcpconnectionattempts.Code) string {
		meaning, _ := mcpconnectionattempts.MeaningOf(code.String())
		return meaning.WhatHappenedForAdmin
	}
	token := func(subject string, server uuid.UUID, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		e := ep(subject, server, mcpconnectionattempts.PartAppSignIn, reason)
		e.Step = mcpconnectionattempts.StepInboundToken.String()
		return e
	}
	// rec takes its part from the step and reason, as recording does.
	rec := func(subject string, server uuid.UUID, step mcpconnectionattempts.Step, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		e := ep(subject, server, mcpconnectionattempts.PartOf(step.String(), reason.String()), reason)
		e.Step = step.String()
		return e
	}
	notConnected := mcpconnectionattempts.CodeInvalidRemoteSession
	opened := func(e mcpconnectionattempts.FailingPerson, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		e.OpeningReason = reason.String()
		return e
	}
	app := problems.App{Family: mcpconnectionattempts.FamilyClaudeCode, Version: "2.1.4"}
	signIn, service, server := mcpconnectionattempts.PartAppSignIn, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.PartServer
	cases := []struct {
		name     string
		problem  problems.Problem
		headline string
		fact     string
	}{
		{
			name: "same server, one server and one reason",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, People: 3,
				Episodes:  []mcpconnectionattempts.FailingPerson{ep("user:a", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken), ep("user:b", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken)},
				SharedApp: app, OtherAppsWorked: true},
			headline: "3 people can't sign in to Linear",
			fact:     "The app's sign-in to Speakeasy fails. " + admin(mcpconnectionattempts.CodeInvalidBearerToken) + " All use Claude Code 2.1.4. Another app worked on this server in this time.",
		},
		{
			name: "same service the provider fixes",
			problem: problems.Problem{Rule: problems.RuleSameService, Scope: problems.Scope{Kind: problems.ScopeService, Key: "mcp.linear.app"}, Part: server, WhoFixes: mcpconnectionattempts.WhoProvider, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, server, mcpconnectionattempts.CodeProviderServerError), ep("user:b", github, server, mcpconnectionattempts.CodeProviderUnavailable)}},
			headline: "2 people can't connect to mcp.linear.app",
			fact:     "Requests to servers using mcp.linear.app are failing.",
		},
		{
			name: "a server that answers other apps",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: server, WhoFixes: mcpconnectionattempts.WhoProvider, People: 2, OtherAppsWorked: true,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, server, mcpconnectionattempts.CodeProviderServerError), ep("user:b", linear, server, mcpconnectionattempts.CodeProviderServerError)}},
			headline: "2 people can't connect to Linear",
			fact:     admin(mcpconnectionattempts.CodeProviderServerError) + " Another app worked on this server in this time.",
		},
		{
			name: "one recorded error on two servers",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: server, WhoFixes: mcpconnectionattempts.WhoProvider, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, server, mcpconnectionattempts.CodeProviderServerError), ep("user:dana", github, server, mcpconnectionattempts.CodeProviderServerError)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. Requests to these servers are failing.",
		},
		{
			name: "requests Speakeasy has to fix",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: server, WhoFixes: mcpconnectionattempts.WhoSpeakeasy, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, server, mcpconnectionattempts.CodeAuthCheckUnavailable), ep("user:b", linear, server, mcpconnectionattempts.CodeTunnelUnavailable)}},
			headline: "2 people can't connect to Linear",
			fact:     "Requests to this server are failing.",
		},
		{
			name: "a service sign-in",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeInvalidGrant), rec("user:b", linear, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderOAuthInvalidGrant)}},
			headline: "2 people can't connect to Linear",
			fact:     "Signing in to the service fails.",
		},
		{
			name: "requests refused once signed in",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected), rec("user:b", linear, mcpconnectionattempts.StepDiscoveryListing, mcpconnectionattempts.CodeProviderRejected)}},
			headline: "2 people can't connect to Linear",
			fact:     "Requests to this server are refused. " + admin(mcpconnectionattempts.CodeProviderRejected),
		},
		{
			name: "one person refused on two servers",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:dana", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected), rec("user:dana", github, mcpconnectionattempts.StepDiscoveryListing, mcpconnectionattempts.CodeProviderRejected)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. Requests to these servers are refused.",
		},
		{
			name: "a member's inactive credential is not a refused request",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderRejected), rec("user:b", linear, mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderRejected)}},
			headline: "2 people can't connect to Linear",
			fact:     "Connecting to the service fails. " + admin(mcpconnectionattempts.CodeProviderRejected),
		},
		{
			name: "one person's inactive member credential on two servers",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:dana", linear, mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderRejected), rec("user:dana", github, mcpconnectionattempts.StepDiscoveryMember, mcpconnectionattempts.CodeProviderRejected)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. Connecting to the service fails.",
		},
		{
			name: "one person's renewal refused on two servers is a sign-in",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:dana", linear, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired), rec("user:dana", github, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamEMARefused)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. Signing in to the service fails.",
		},
		{
			name: "an agent's missing connection at consent is not the approver's to connect",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: signIn, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:dana", linear, mcpconnectionattempts.StepInboundConsent, notConnected)}},
			headline: "Dana Reyes can't sign in to Linear",
			fact:     "On Linear. The app's sign-in to Speakeasy fails. " + admin(notConnected),
		},
		{
			name: "a service failing at sign-in for one person and refusing another's requests",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderRejected), rec("user:b", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRejected)}},
			headline: "2 people can't connect to Linear",
			fact:     "Connecting to the service fails. " + admin(mcpconnectionattempts.CodeProviderRejected),
		},
		{
			name: "a sign-in to renew, found on a request, says only what was recorded",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeUpstreamReconnectRequired), rec("user:b", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeUpstreamReconnectRequired)}},
			headline: "2 people can't connect to Linear",
			fact:     admin(mcpconnectionattempts.CodeUpstreamReconnectRequired),
		},
		{
			name: "requests that failed inside Speakeasy say only what was recorded",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInternalError), rec("user:b", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInternalError)}},
			headline: "2 people can't connect to Linear",
			fact:     admin(mcpconnectionattempts.CodeInternalError),
		},
		{
			name: "requests that failed different ways, none refused",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepMCPRequest, notConnected), rec("user:b", linear, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeCallerCredentialMissing)}},
			headline: "2 people can't connect to Linear",
			fact:     "Requests to this server are failing.",
		},
		{
			name: "account connections that stopped being accepted, found on a request",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: service, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepMCPRequest, notConnected), rec("user:b", linear, mcpconnectionattempts.StepMCPRequest, notConnected)}},
			headline: "Connections to Linear stopped working for 2 people",
			fact:     "Each of these people had calls to Linear work in the 7 days before. Now some of their calls find no usable account connection. An admin may want to look.",
		},
		{
			name: "no account connected beside a sign-in to Speakeasy that fails",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepInboundToken, notConnected), rec("user:b", linear, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeRefreshTokenRevoked)}},
			headline: "2 people can't connect to Linear",
			fact:     "The app's sign-in to Speakeasy fails, or there is no usable account connection for the server.",
		},
		{
			name: "same app version on two servers",
			problem: problems.Problem{Rule: problems.RuleSameAppVersion, Scope: problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyClaudeCode + "@2.0.1"}, Part: signIn, People: 2,
				Episodes:  []mcpconnectionattempts.FailingPerson{ep("user:a", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken), ep("user:b", github, signIn, mcpconnectionattempts.CodeInvalidBearerToken)},
				SharedApp: problems.App{Family: mcpconnectionattempts.FamilyClaudeCode, Version: "2.0.1"}, OtherAppsWorked: true},
			headline: "2 people on Claude Code 2.0.1 can't sign in",
			fact:     "On Linear and GitHub. The app's sign-in to Speakeasy fails. Another app worked on each of these servers in this time.",
		},
		{
			name: "same app version on one server",
			problem: problems.Problem{Rule: problems.RuleSameAppVersion, Scope: problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyClaudeCode + "@2.0.1"}, Part: signIn, People: 2,
				Episodes:  []mcpconnectionattempts.FailingPerson{ep("user:a", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken), ep("user:b", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken)},
				SharedApp: problems.App{Family: mcpconnectionattempts.FamilyClaudeCode, Version: "2.0.1"}, OtherAppsWorked: true},
			headline: "2 people on Claude Code 2.0.1 can't sign in",
			fact:     "On Linear. The app's sign-in to Speakeasy fails. " + admin(mcpconnectionattempts.CodeInvalidBearerToken) + " Another app worked on this server in this time.",
		},
		{
			name: "same app version on one server and before reaching a server",
			problem: problems.Problem{Rule: problems.RuleSameAppVersion, Scope: problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyClaudeCode + "@2.0.1"}, Part: signIn, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken), func() mcpconnectionattempts.FailingPerson {
					e := ep("user:b", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken)
					e.ServerKind, e.ServerID = "authorization_server", "https://auth.example.com"
					return e
				}()},
				SharedApp: problems.App{Family: mcpconnectionattempts.FamilyClaudeCode, Version: "2.0.1"}, OtherAppsWorked: true},
			headline: "2 people on Claude Code 2.0.1 can't sign in",
			fact:     "On Linear, and before reaching an MCP server. The app's sign-in to Speakeasy fails. Another app worked on this server in this time.",
		},
		{
			name: "one person with a rejected saved key on one server",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, service, mcpconnectionattempts.CodeStaticKeyRejected)}},
			headline: "Dana Reyes can't connect to Linear",
			fact:     "On Linear. " + admin(mcpconnectionattempts.CodeStaticKeyRejected),
		},
		{
			name: "one person with a rejected saved key on two servers",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, service, mcpconnectionattempts.CodeStaticKeyRejected), ep("user:dana", github, service, mcpconnectionattempts.CodeStaticKeyRejected)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. The saved credential for the service is failing.",
		},
		{
			name: "a sign-in check that failed on two servers",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: server, WhoFixes: mcpconnectionattempts.WhoSpeakeasy, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, server, mcpconnectionattempts.CodeAuthCheckUnavailable), ep("user:dana", github, server, mcpconnectionattempts.CodeAuthCheckUnavailable)}},
			headline: "Dana Reyes can't connect to 2 MCP servers",
			fact:     "On Linear and GitHub. Requests to these servers are failing.",
		},
		{
			name: "same service where another app worked",
			problem: problems.Problem{Rule: problems.RuleSameService, Scope: problems.Scope{Kind: problems.ScopeService, Key: "mcp.linear.app"}, Part: server, WhoFixes: mcpconnectionattempts.WhoProvider, People: 2, OtherAppsWorked: true,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, server, mcpconnectionattempts.CodeProviderServerError), ep("user:b", github, server, mcpconnectionattempts.CodeProviderServerError)}},
			headline: "2 people can't connect to mcp.linear.app",
			fact:     "Requests to servers using mcp.linear.app are failing. Another app worked on at least one of the servers using mcp.linear.app in this time.",
		},
		{
			name: "mixed saved credentials including a misconfiguration",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: service, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, service, mcpconnectionattempts.CodeStaticKeyRejected), ep("user:dana", linear, service, mcpconnectionattempts.CodeCredentialMisconfigured)}},
			headline: "Dana Reyes can't connect to Linear",
			fact:     "On Linear. The saved credential for the service is failing.",
		},
		{
			name: "same server where account connections stopped being accepted",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 7,
				Episodes:  []mcpconnectionattempts.FailingPerson{token("user:a", linear, notConnected), token("user:b", linear, notConnected)},
				SharedApp: app, OtherAppsWorked: true},
			headline: "Connections to Linear stopped working for 7 people",
			fact:     "All use Claude Code 2.1.4. Each of these people had calls to Linear work in the 7 days before. Now some of their calls find no usable account connection. An admin may want to look.",
		},
		{
			name: "two servers where one has a name",
			problem: problems.Problem{Rule: problems.RuleSameAppVersion, Scope: problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyClaudeCode + "@2.0.1"}, Part: signIn, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken), ep("user:b", uuid.New(), signIn, mcpconnectionattempts.CodeInvalidBearerToken)}},
			headline: "2 people on Claude Code 2.0.1 can't sign in",
			fact:     "On Linear and 1 other MCP server. The app's sign-in to Speakeasy fails.",
		},
		{
			name: "only the latest reason decides",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{opened(token("user:a", linear, notConnected), mcpconnectionattempts.CodeInvalidBearerToken), opened(token("user:b", linear, notConnected), mcpconnectionattempts.CodeInvalidBearerToken)}},
			headline: "Connections to Linear stopped working for 2 people",
			fact:     "Each of these people had calls to Linear work in the 7 days before. Now some of their calls find no usable account connection. An admin may want to look.",
		},
		{
			name: "an opening connect reason with another latest reason keeps today's wording",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{opened(token("user:a", linear, mcpconnectionattempts.CodeInvalidBearerToken), notConnected), opened(token("user:b", linear, mcpconnectionattempts.CodeInvalidBearerToken), notConnected)}},
			headline: "2 people can't sign in to Linear",
			fact:     "The app's sign-in to Speakeasy fails. " + admin(mcpconnectionattempts.CodeInvalidBearerToken),
		},
		{
			name: "a connect run that reached no MCP server says only what was recorded",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{func() mcpconnectionattempts.FailingPerson {
					e := token("user:dana", linear, notConnected)
					e.ServerKind, e.ServerID = "authorization_server", "https://auth.example.com"
					return e
				}()}},
			headline: "Dana Reyes can't connect",
			fact:     admin(notConnected),
		},
		{
			name: "some people have not connected their account and others must sign in again",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{token("user:a", linear, notConnected), ep("user:b", linear, signIn, mcpconnectionattempts.CodeInvalidBearerToken)}},
			headline: "2 people can't connect to Linear",
			fact:     "The app's sign-in to Speakeasy fails, or there is no usable account connection for the server.",
		},
		{
			name: "no usable connection found when approving an agent is the agent's, not the approver's",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{rec("user:a", linear, mcpconnectionattempts.StepInboundConsent, notConnected), rec("user:b", linear, mcpconnectionattempts.StepInboundConsent, notConnected)}},
			headline: "2 people can't sign in to Linear",
			fact:     "The app's sign-in to Speakeasy fails. " + admin(notConnected),
		},
		{
			name: "sign-in not set up on the token step",
			problem: problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: linear.String()}, Part: signIn, WhoFixes: mcpconnectionattempts.WhoAdmin, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{token("user:a", linear, mcpconnectionattempts.CodeUpstreamSignInNotSetUp), token("user:b", linear, mcpconnectionattempts.CodeUpstreamSignInNotSetUp)}},
			headline: "2 people can't sign in to Linear",
			fact:     "The app's sign-in to Speakeasy fails. " + admin(mcpconnectionattempts.CodeUpstreamSignInNotSetUp),
		},
	}
	cases = append(cases, struct {
		name     string
		problem  problems.Problem
		headline string
		fact     string
	}{
		name: "one person signing in on no server",
		problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: signIn, People: 1,
			Episodes: []mcpconnectionattempts.FailingPerson{{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:dana", ServerKind: "authorization_server", ServerID: "issuer", Part: signIn, Reason: mcpconnectionattempts.CodePKCEMismatch.String(), OpeningReason: mcpconnectionattempts.CodePKCEMismatch.String()}}}},
		headline: "Dana Reyes can't sign in",
		fact:     "The app's sign-in to Speakeasy fails. " + admin(mcpconnectionattempts.CodePKCEMismatch),
	})
	viaGateway := ep("user:dana", uuid.New(), server, mcpconnectionattempts.CodeProviderServerError)
	viaGateway.ServerKind, viaGateway.MemberID = "meta", linear.String()
	cases = append(cases, struct {
		name     string
		problem  problems.Problem
		headline string
		fact     string
	}{
		name: "one person on one server directly and through a gateway",
		problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:dana"}, Part: server, WhoFixes: mcpconnectionattempts.WhoProvider, People: 1,
			Episodes: []mcpconnectionattempts.FailingPerson{ep("user:dana", linear, server, mcpconnectionattempts.CodeProviderServerError), viaGateway}},
		headline: "Dana Reyes can't connect to Linear",
		fact:     "On Linear. " + admin(mcpconnectionattempts.CodeProviderServerError),
	})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.problem.Since, tc.problem.LastFailedAt = time.Now(), time.Now()
			view, _ := problemView(n, tc.problem, "")
			require.Equal(t, tc.headline, view.Headline)
			require.Equal(t, tc.fact, view.Fact)
			for _, code := range mcpconnectionattempts.Codes() {
				require.NotContains(t, strings.Fields(view.Headline), code, "no reason codes in headlines")
			}
			require.NotContains(t, view.Fact, "not answering", "a recorded failure is not proof the server is down")
			for _, second := range []string{"your", "Your", "We ", "You "} {
				require.NotContains(t, view.Fact, second, "the fact line never speaks to the person")
			}
			require.NotContains(t, view.Fact, "not accepted")
			if stoppedConnections(tc.problem) {
				require.NotContains(t, view.Headline, "can't sign in", "people whose account connections stopped are not failing to sign in")
			}
			if allSavedCredential(tc.problem) {
				require.NotContains(t, view.Fact, "Signing in", "nobody signs in with a saved key")
			}
		})
	}
}

func TestCapProblems_KeepsTheFirstHundred(t *testing.T) {
	t.Parallel()
	all := make([]problems.Problem, maxProblems+1)
	for i := range all {
		all[i].ID = strconv.Itoa(i)
	}
	shown, total := capProblems(all, maxProblems)
	require.Len(t, shown, maxProblems)
	require.Equal(t, int64(maxProblems+1), total)
	require.Equal(t, "0", shown[0].ID, "the most people first stay")
}

func TestCapProblems_PutsWhatEachPersonFixesLast(t *testing.T) {
	t.Parallel()
	all := []problems.Problem{
		{ID: "person-7", WhoFixes: mcpconnectionattempts.WhoPerson, People: 7},
		{ID: "admin-3", WhoFixes: mcpconnectionattempts.WhoAdmin, People: 3},
		{ID: "person-2", WhoFixes: mcpconnectionattempts.WhoPerson, People: 2},
		{ID: "provider-2", WhoFixes: mcpconnectionattempts.WhoProvider, People: 2},
		{ID: "speakeasy-1", WhoFixes: mcpconnectionattempts.WhoSpeakeasy, People: 1},
		{ID: "unknown-1", WhoFixes: mcpconnectionattempts.WhoNobody, People: 1},
	}
	shown, total := capProblems(all, maxProblems)
	require.Equal(t, int64(6), total)
	ids := make([]string, len(shown))
	for i, p := range shown {
		ids[i] = p.ID
	}
	require.Equal(t, []string{"admin-3", "provider-2", "speakeasy-1", "unknown-1", "person-7", "person-2"}, ids, "the grouping's order stays inside each group")
}

func TestCapProblems_CapsAfterOrdering(t *testing.T) {
	t.Parallel()
	all := make([]problems.Problem, maxProblems+1)
	for i := range all {
		all[i].ID, all[i].WhoFixes = strconv.Itoa(i), mcpconnectionattempts.WhoPerson
	}
	all[maxProblems].WhoFixes = mcpconnectionattempts.WhoAdmin
	shown, total := capProblems(all, maxProblems)
	require.Len(t, shown, maxProblems)
	require.Equal(t, int64(maxProblems+1), total)
	require.Equal(t, strconv.Itoa(maxProblems), shown[0].ID, "an admin's problem past the cap is listed first")
	require.Equal(t, strconv.Itoa(maxProblems-2), shown[maxProblems-1].ID, "the last person's problem is cut")
}

func TestWhoFixesOf_NamesEveryParty(t *testing.T) {
	t.Parallel()
	require.Equal(t, gen.SuspectedProblemWhoFixes("unknown"), whoFixesOf(mcpconnectionattempts.WhoNobody))
	for _, w := range []mcpconnectionattempts.WhoFixes{mcpconnectionattempts.WhoPerson, mcpconnectionattempts.WhoAdmin, mcpconnectionattempts.WhoProvider, mcpconnectionattempts.WhoApp, mcpconnectionattempts.WhoSpeakeasy} {
		require.Equal(t, gen.SuspectedProblemWhoFixes(w), whoFixesOf(w))
	}
}

func TestAnswerProblems_IsTemporarilyUnavailableButKeepsRefusals(t *testing.T) {
	t.Parallel()
	s := &Service{logger: testenv.NewLogger(t)}
	expired, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	var shareable *oops.ShareableError
	require.ErrorAs(t, s.answerProblems(expired, fmt.Errorf("read: %w", context.DeadlineExceeded)), &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code)
	require.ErrorAs(t, s.answerProblems(expired, oops.E(oops.CodeUnexpected, errors.New("boom"), "load names")), &shareable)
	require.Equal(t, oops.CodeUnavailable, shareable.Code, "any read past the budget")
	require.ErrorAs(t, s.answerProblems(expired, oops.C(oops.CodeForbidden)), &shareable)
	require.Equal(t, oops.CodeForbidden, shareable.Code)
	require.ErrorAs(t, s.answerProblems(t.Context(), oops.E(oops.CodeUnexpected, errors.New("boom"), "load names")), &shareable)
	require.Equal(t, oops.CodeUnexpected, shareable.Code, "inside the budget nothing changes")
}

// Only a suspected problems request answers a timeout or a read over its limits as unavailable; other methods answer as before.
func TestUnexpected_MapsTimeoutsOnlyInAProblemsRequest(t *testing.T) {
	t.Parallel()
	tooLarge := fmt.Errorf("read: %w", mcpconnectionattempts.ErrReadTooLarge)
	for _, tc := range []struct {
		name     string
		problems bool
		expired  bool
		err      error
		code     oops.Code
	}{
		{"another method past its deadline", false, true, errors.New("stalled"), oops.CodeUnexpected},
		{"a problems request past its budget", true, true, errors.New("stalled"), oops.CodeUnavailable},
		{"a problems read over its limits", true, false, tooLarge, oops.CodeUnavailable},
		{"anything else in a problems request", true, false, errors.New("broken"), oops.CodeUnexpected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &Service{logger: testenv.NewLogger(t), problemsDeadline: time.Minute}
			if tc.expired {
				s.problemsDeadline = -time.Second
			}
			ctx, cancel := context.WithTimeout(t.Context(), s.problemsDeadline)
			if tc.problems {
				ctx, cancel = s.problemsContext(t.Context())
			}
			t.Cleanup(cancel)
			err := s.unexpected(ctx, tc.err, "load server names")
			if tc.problems {
				err = s.answerProblems(ctx, err)
			}
			var shareable *oops.ShareableError
			require.ErrorAs(t, err, &shareable)
			require.Equal(t, tc.code, shareable.Code)
			if tc.code == oops.CodeUnexpected {
				require.Contains(t, shareable.Error(), "load server names")
			}
		})
	}
}

// The list and detail say whether since is a start, and each person's first failure says it for that person.
func TestProblemViews_SayWhetherSinceIsAStart(t *testing.T) {
	t.Parallel()
	server := uuid.New()
	at := time.Date(2026, 12, 3, 23, 50, 0, 0, time.UTC)
	ep := func(subject string, opened time.Time, start mcpconnectionattempts.Start) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{
			SubjectURN: subject, ServerKind: "mcp", ServerID: server.String(), Part: mcpconnectionattempts.PartAppSignIn,
			Reason: mcpconnectionattempts.CodeInvalidBearerToken.String(), OpenedAt: opened, Start: start, LastFailureAt: opened.Add(time.Hour),
		}}
	}
	p := problems.Problem{
		Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: server.String()}, Part: mcpconnectionattempts.PartAppSignIn, People: 2,
		Since: at, SinceStart: mcpconnectionattempts.StartEarliestSeen, LastFailedAt: at.Add(2 * time.Hour),
		Episodes: []mcpconnectionattempts.FailingPerson{
			ep("user:a", at, mcpconnectionattempts.StartFirstFailure),
			ep("user:b", at.Add(time.Hour), mcpconnectionattempts.StartFirstFailure),
			ep("user:b", at.Add(2*time.Hour), mcpconnectionattempts.StartEarliestSeen),
		},
	}
	n := names{servers: map[string][]repo.ListServerNamesRow{server.String(): {{ID: server, Name: "Linear", Kind: "mcp"}}}, people: map[string]person{}}
	view, widened := problemView(n, p, "")
	require.Equal(t, gen.SuspectedProblemStart("earliest_seen"), *view.SinceStart)
	require.Equal(t, at.Format(time.RFC3339), view.Since)

	rows := detailRowsOf(p)
	detail := detailView(n, p, view, widened, rows, nil, nil, at.Add(3*time.Hour))
	require.Equal(t, view.SinceStart, detail.SinceStart)
	starts := map[string]gen.SuspectedProblemStart{}
	for i, row := range rows.people {
		starts[row.subject] = *detail.People[i].FirstFailedStart
	}
	require.Equal(t, map[string]gen.SuspectedProblemStart{"user:a": "first_failure", "user:b": "earliest_seen"}, starts, "a person's first failure is a start only when each of their runs' is")

	p.SinceStart = ""
	view, _ = problemView(n, p, "")
	require.Equal(t, gen.SuspectedProblemStart("first_failure"), *view.SinceStart)
}

// Staff read the catalog's cause only when everyone shares one reason on one server, as the fact line does.
func TestAdminCause_OnlyForOneSharedReasonOnOneServer(t *testing.T) {
	t.Parallel()
	episode := func(server string, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{ServerKind: "mcp", ServerID: server, Reason: reason.String()}}
	}
	rejected, ok := mcpconnectionattempts.MeaningOf(mcpconnectionattempts.CodeProviderRejected.String())
	require.True(t, ok)
	one, other := uuid.NewString(), uuid.NewString()

	require.Equal(t, rejected.WhatHappenedForAdmin, adminCause(problems.Problem{Episodes: []mcpconnectionattempts.FailingPerson{episode(one, mcpconnectionattempts.CodeProviderRejected), episode(one, mcpconnectionattempts.CodeProviderRejected)}}))
	require.Empty(t, adminCause(problems.Problem{Episodes: []mcpconnectionattempts.FailingPerson{episode(one, mcpconnectionattempts.CodeExpired), episode(one, mcpconnectionattempts.CodeProviderRejected)}}), "reasons differ")
	require.Empty(t, adminCause(problems.Problem{Episodes: []mcpconnectionattempts.FailingPerson{episode(one, mcpconnectionattempts.CodeProviderRejected), episode(other, mcpconnectionattempts.CodeProviderRejected)}}), "two servers")
	require.Empty(t, adminCause(problems.Problem{}), "no episodes")
}

// A staff alert's lines: the headline with literal names and a bold count, the step that fails with
// the catalog's cause under the fact line's rule, and who owns the fix.
func TestAlertLines_EachStageOwnerAndShape(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	n := names{
		servers: map[string][]repo.ListServerNamesRow{wiki.String(): {{ID: wiki, Name: "`wiki`", Kind: "mcp"}}},
		people:  map[string]person{}, providers: map[string]string{},
		hidden: &anonymous{labels: map[string]int{}, problemKey: nil, unnumbered: false},
	}
	ep := func(server uuid.UUID, step mcpconnectionattempts.Step, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:" + uuid.NewString(), ServerKind: "mcp", ServerID: server.String(), Step: step.String(), Reason: reason.String(), OpeningReason: reason.String()}}
	}
	onWiki := func(part mcpconnectionattempts.Part, who mcpconnectionattempts.WhoFixes, episodes ...mcpconnectionattempts.FailingPerson) problems.Problem {
		return problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: part, WhoFixes: who, People: len(episodes), Episodes: episodes}
	}
	token, request, inbound := mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.StepInboundToken
	unreachable, rejected, limited := mcpconnectionattempts.CodeProviderUnreachable, mcpconnectionattempts.CodeProviderRejected, mcpconnectionattempts.CodeProviderRateLimited
	unreachableCause := "Speakeasy could not reach the service or the server, or it did not answer in time."
	refusedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	refused := func(subject string) mcpconnectionattempts.FailingPerson {
		e := ep(wiki, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeInvalidGrant)
		e.SubjectURN, e.OpenedAt, e.ProviderRefusedAt, e.ProviderRefusalReason = subject, refusedAt, refusedAt, mcpconnectionattempts.CodeInvalidGrant.String()
		return e
	}
	renew := func(subject string) mcpconnectionattempts.FailingPerson {
		e := refused(subject)
		e.Reason, e.OpeningReason = mcpconnectionattempts.CodeUpstreamReconnectRequired.String(), mcpconnectionattempts.CodeUpstreamReconnectRequired.String()
		e.ProviderRefusalReason = mcpconnectionattempts.CodeUpstreamReconnectRequired.String()
		return e
	}
	unnamed := func(subject string) mcpconnectionattempts.FailingPerson {
		e := refused(subject)
		e.ProviderRefusalReason = ""
		return e
	}
	refusedThenGone := func(subject string) mcpconnectionattempts.FailingPerson {
		e := refused(subject)
		e.Step, e.Reason = request.String(), mcpconnectionattempts.CodeInvalidRemoteSession.String()
		return e
	}
	gone := func(subject string) mcpconnectionattempts.FailingPerson {
		e := ep(wiki, request, mcpconnectionattempts.CodeInvalidRemoteSession)
		e.SubjectURN, e.OpenedAt = subject, refusedAt.Add(time.Hour)
		return e
	}
	stoppedCause := "Cause: their calls worked in the 7 days before, and now some find no usable account connection."
	refusedCause := stoppedCause + " The service no longer accepts the person's saved sign-in."

	cases := []struct {
		name                          string
		problem                       problems.Problem
		headline, servers, cause, fix string
	}{
		{
			name:     "service sign-in, one shared reason",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoProvider, ep(wiki, token, unreachable), ep(wiki, token, unreachable)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: sign-in to the service fails. " + unreachableCause,
			fix:      "Fix: the service provider, via their admin (wait a few minutes and try again)",
		},
		{
			name:     "requests refused, each person reconnects",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, ep(wiki, request, rejected), ep(wiki, request, rejected), ep(wiki, request, rejected)),
			headline: "3 people can't connect to `wiki`",
			cause:    "Cause: requests are refused. The server or the service rejected the person's saved access.",
			fix:      "Fix: each person (reconnect; if it keeps happening, ask your admin)",
		},
		{
			name:     "requests failing at the server",
			problem:  onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoProvider, ep(wiki, request, unreachable), ep(wiki, request, unreachable)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: requests are failing. " + unreachableCause,
			fix:      "Fix: the service provider, via their admin (wait a few minutes and try again)",
		},
		{
			name:     "mixed reasons, one owner",
			problem:  onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoProvider, ep(wiki, request, limited), ep(wiki, request, unreachable)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: requests are failing. Mixed reasons.",
			fix:      "Fix: the service provider, via their admin",
		},
		{
			name:     "mixed reasons and owners",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoProvider, ep(wiki, request, rejected), ep(wiki, request, unreachable)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: requests are failing. Mixed reasons.",
			fix:      "Fix: unclear, mixed reasons",
		},
		{
			name:     "stopped after recent use",
			problem:  onWiki(mcpconnectionattempts.PartAppSignIn, mcpconnectionattempts.WhoPerson, ep(wiki, inbound, mcpconnectionattempts.CodeInvalidRemoteSession), ep(wiki, inbound, mcpconnectionattempts.CodeInvalidRemoteSession)),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    stoppedCause,
			fix:      "Fix: their admin should look",
		},
		{
			name:     "stopped after the service refused each renewal",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refused("user:a"), refused("user:b")),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    refusedCause,
			fix:      "Fix: each person (reconnect to the service)",
		},
		{
			name: "stopped after refused renewals and the failures they lead to",
			problem: func() problems.Problem {
				p := onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refused("user:a"), gone("user:a"), refused("user:b"))
				p.People = 2
				return p
			}(),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    refusedCause,
			fix:      "Fix: each person (reconnect to the service)",
		},
		{
			name:     "stopped after refusals with different reasons names the owner alone",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refused("user:a"), renew("user:b")),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    stoppedCause,
			fix:      "Fix: each person",
		},
		{
			name:     "stopped after refusals, then later failures in the same episode, keeps the refusal's advice",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refusedThenGone("user:a"), refusedThenGone("user:b")),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    refusedCause,
			fix:      "Fix: each person (reconnect to the service)",
		},
		{
			name:     "stopped after a refusal with no reason recorded names the owner alone",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refused("user:a"), unnamed("user:b")),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    stoppedCause,
			fix:      "Fix: each person",
		},
		{
			name:     "stopped, one person with no refusal recorded",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoPerson, refused("user:a"), gone("user:b")),
			headline: "Connections to `wiki` stopped working for 2 people",
			cause:    stoppedCause,
			fix:      "Fix: their admin should look",
		},
		{
			name:     "the app's sign-in to Speakeasy",
			problem:  onWiki(mcpconnectionattempts.PartAppSignIn, mcpconnectionattempts.WhoPerson, ep(wiki, request, mcpconnectionattempts.CodeInvalidBearerToken), ep(wiki, request, mcpconnectionattempts.CodeInvalidBearerToken)),
			headline: "2 people can't sign in to `wiki`",
			cause:    "Cause: the app's sign-in to Speakeasy fails. This server could not accept the sign-in the app presented.",
			fix:      "Fix: each person (connect to the server again)",
		},
		{
			name:     "a saved credential",
			problem:  onWiki(mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.WhoAdmin, ep(wiki, request, mcpconnectionattempts.CodeStaticKeyRejected), ep(wiki, request, mcpconnectionattempts.CodeStaticKeyRejected)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: the server's access to the service fails. The server, or the API one of its tools calls, rejected the credential saved for it.",
			fix:      "Fix: their admin (update the key for this server)",
		},
		{
			name: "a service across servers",
			problem: problems.Problem{Rule: problems.RuleSameService, Scope: problems.Scope{Kind: problems.ScopeService, Key: "https://auth.example.com"}, Part: mcpconnectionattempts.PartServiceSignIn, WhoFixes: mcpconnectionattempts.WhoProvider, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep(wiki, token, unreachable), ep(uuid.New(), token, unreachable)}},
			headline: "2 people can't connect to `auth.example.com`",
			servers:  "on `wiki` and 1 other MCP server",
			cause:    "Cause: sign-in to the service fails.",
			fix:      "Fix: the service provider, via their admin (wait a few minutes and try again)",
		},
		{
			name: "one person names the server once",
			problem: problems.Problem{Rule: problems.RuleOnePerson, Scope: problems.Scope{Kind: problems.ScopePerson, Key: "user:a"}, Part: mcpconnectionattempts.PartServer, WhoFixes: mcpconnectionattempts.WhoProvider, People: 1,
				Episodes: []mcpconnectionattempts.FailingPerson{ep(wiki, request, unreachable)}},
			headline: "One person can't connect to `wiki`",
			cause:    "Cause: requests are failing. " + unreachableCause,
			fix:      "Fix: the service provider, via their admin (wait a few minutes and try again)",
		},
		{
			name: "one app version on one server names the server",
			problem: problems.Problem{Rule: problems.RuleSameAppVersion, Scope: problems.Scope{Kind: problems.ScopeAppVersion, Key: mcpconnectionattempts.FamilyCursor + "@2.0.1"}, Part: mcpconnectionattempts.PartAppSignIn, WhoFixes: mcpconnectionattempts.WhoPerson, People: 2,
				Episodes: []mcpconnectionattempts.FailingPerson{ep(wiki, request, mcpconnectionattempts.CodeInvalidBearerToken), ep(wiki, request, mcpconnectionattempts.CodeInvalidBearerToken)}, SharedApp: problems.App{Family: mcpconnectionattempts.FamilyCursor, Version: "2.0.1"}},
			headline: "2 people on Cursor 2.0.1 can't sign in",
			servers:  "on `wiki`",
			cause:    "Cause: the app's sign-in to Speakeasy fails. This server could not accept the sign-in the app presented.",
			fix:      "Fix: each person (connect to the server again)",
		},
		{
			name:     "an admin's shared reason keeps the whole next step",
			problem:  onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoAdmin, ep(wiki, request, mcpconnectionattempts.CodeTunnelAtCapacity), ep(wiki, request, mcpconnectionattempts.CodeTunnelAtCapacity)),
			headline: "2 people can't connect to `wiki`",
			cause:    "Cause: requests are failing. The private connection's tunnel was too busy to take the request.",
			fix:      "Fix: their admin (try again shortly; if it keeps happening, check the tunnel capacity)",
		},
		{
			name:     "no reason recorded",
			problem:  onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoNobody, mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:a", ServerKind: "mcp", ServerID: wiki.String()}}),
			headline: "1 person can't connect to `wiki`",
			cause:    "Cause: requests are failing.",
			fix:      "Fix: unclear",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.headline, alertHeadline(n, tc.problem))
			require.Equal(t, tc.servers, alertServers(n, tc.problem, tc.headline, ""))
			require.Equal(t, tc.cause, alertCause(tc.problem))
			require.Equal(t, tc.fix, alertFix(tc.problem))
		})
	}
}

// When the service refused everyone's renewal, a stopped problem's alert names the owner its listing reports.
// The listing reports a person for every stopped problem; without a known refusal the alert says an admin should look.
func TestAlertFix_StoppedAgreesWithListedWhoFixes(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	refusedAt := now.Add(-30 * time.Hour)
	var episodes []mcpconnectionattempts.FailingPerson
	for _, subject := range []string{"user:a", "user:b"} {
		episodes = append(episodes, mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{
			SubjectURN: subject, ServerKind: "mcp", ServerID: wiki.String(), Part: mcpconnectionattempts.PartServiceSignIn,
			Step: mcpconnectionattempts.StepProviderRefresh.String(), Reason: mcpconnectionattempts.CodeUpstreamReconnectRequired.String(), OpeningReason: mcpconnectionattempts.CodeUpstreamReconnectRequired.String(),
			OpenedAt: refusedAt, ReasonSince: refusedAt, LastFailureAt: now.Add(-time.Hour), ProviderRefusedAt: refusedAt, ProviderRefusalReason: mcpconnectionattempts.CodeUpstreamReconnectRequired.String(),
		}, LastAnsweredForPersonAt: refusedAt.Add(-48 * time.Hour)})
	}
	got := problems.Group("org", episodes, nil, nil, now)
	require.Len(t, got, 1)
	p := got[0]
	require.True(t, stoppedConnections(p))

	n := names{servers: map[string][]repo.ListServerNamesRow{wiki.String(): {{ID: wiki, Name: "wiki", Kind: "mcp"}}}, people: map[string]person{}}
	view, _ := problemView(n, p, "")
	listed := mcpconnectionattempts.WhoFixes(*view.WhoFixes)
	require.Equal(t, mcpconnectionattempts.WhoPerson, listed)
	require.Equal(t, "Fix: "+listed.Contact()+" (reconnect to the service)", alertFix(p))
}

// A refused renewal followed by a missing session and a request to reconnect reads the same whether its
// failures were recorded as one episode or as several: the advice comes from the refusal.
func TestAlertLines_StoppedChainReadsTheSameInOneOrSeparateEpisodes(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	refusedAt := now.Add(-30 * time.Hour)
	episode := func(subject string, part mcpconnectionattempts.Part, step mcpconnectionattempts.Step, reason mcpconnectionattempts.Code, opened time.Time) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{
			SubjectURN: subject, ServerKind: "mcp", ServerID: wiki.String(), Part: part, Step: step.String(), Reason: reason.String(), OpeningReason: reason.String(),
			OpenedAt: opened, ReasonSince: opened, LastFailureAt: now.Add(-time.Hour),
		}, LastAnsweredForPersonAt: refusedAt.Add(-48 * time.Hour)}
	}
	renewOnToken := func(subject string) mcpconnectionattempts.FailingPerson {
		return episode(subject, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeUpstreamReconnectRequired, refusedAt.Add(2*time.Hour))
	}
	one := func(subject string) []mcpconnectionattempts.FailingPerson {
		e := episode(subject, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, refusedAt)
		e.OpeningReason, e.ProviderRefusedAt, e.ProviderRefusalReason = mcpconnectionattempts.CodeUpstreamReconnectRequired.String(), refusedAt, mcpconnectionattempts.CodeUpstreamReconnectRequired.String()
		return []mcpconnectionattempts.FailingPerson{e, renewOnToken(subject)}
	}
	separate := func(subject string) []mcpconnectionattempts.FailingPerson {
		e := episode(subject, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.StepProviderRefresh, mcpconnectionattempts.CodeUpstreamReconnectRequired, refusedAt)
		e.ProviderRefusedAt, e.ProviderRefusalReason = refusedAt, mcpconnectionattempts.CodeUpstreamReconnectRequired.String()
		gone := episode(subject, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeInvalidRemoteSession, refusedAt.Add(time.Hour))
		return []mcpconnectionattempts.FailingPerson{e, gone, renewOnToken(subject)}
	}
	for name, shape := range map[string]func(string) []mcpconnectionattempts.FailingPerson{"one episode": one, "separate episodes": separate} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := problems.Group("org", append(shape("user:a"), shape("user:b")...), nil, nil, now)
			require.Len(t, got, 1)
			require.True(t, stoppedConnections(got[0]))
			require.Equal(t, "Cause: their calls worked in the 7 days before, and now some find no usable account connection. The person's connection to the service can no longer be renewed automatically.", alertCause(got[0]))
			require.Equal(t, "Fix: each person (reconnect to the service)", alertFix(got[0]))
		})
	}
}

// A refusal recorded on episodes changes nothing in an alert for a problem whose connections did not stop.
func TestAlertLines_NotStoppedIgnoreRefusals(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	refusedAt := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	ep := func(subject string, step mcpconnectionattempts.Step, reason string) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: subject, ServerKind: "mcp", ServerID: wiki.String(), Step: step.String(), Reason: reason, OpeningReason: reason, OpenedAt: refusedAt}}
	}
	refuse := func(p problems.Problem) problems.Problem {
		p.Episodes = slices.Clone(p.Episodes)
		for i := range p.Episodes {
			p.Episodes[i].ProviderRefusedAt, p.Episodes[i].ProviderRefusalReason = refusedAt, mcpconnectionattempts.CodeInvalidGrant.String()
		}
		return p
	}
	invalidClient := mcpconnectionattempts.CodeProviderOAuthInvalidClient.String()
	p := problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: mcpconnectionattempts.PartServiceSignIn, WhoFixes: mcpconnectionattempts.WhoAdmin, People: 2,
		Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", mcpconnectionattempts.StepProviderToken, invalidClient), ep("user:b", mcpconnectionattempts.StepProviderToken, invalidClient)}}
	require.Contains(t, alertFix(refuse(p)), "check the client ID and secret")

	for _, code := range mcpconnectionattempts.Codes() {
		for _, step := range []mcpconnectionattempts.Step{mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.StepProviderRefresh} {
			for _, part := range []mcpconnectionattempts.Part{mcpconnectionattempts.PartServer, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.PartAppSignIn} {
				meaning, _ := mcpconnectionattempts.MeaningOf(code)
				p := problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: part, WhoFixes: meaning.WhoFixes, People: 2,
					Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", step, code), ep("user:b", step, code)}}
				if stoppedConnections(p) {
					continue
				}
				require.Equal(t, alertFix(p), alertFix(refuse(p)), code)
				require.Equal(t, alertCause(p), alertCause(refuse(p)), code)
			}
		}
	}
}

// Every reason's cause line stays short: the step and at most one sentence of the catalog's cause.
func TestAlertCause_StaysShortForEveryReason(t *testing.T) {
	t.Parallel()
	server := uuid.New()
	longest := ""
	for _, code := range mcpconnectionattempts.Codes() {
		for _, step := range []mcpconnectionattempts.Step{mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.StepProviderRefresh} {
			for _, part := range []mcpconnectionattempts.Part{mcpconnectionattempts.PartServer, mcpconnectionattempts.PartServiceSignIn, mcpconnectionattempts.PartAppSignIn} {
				for _, refusedAt := range []time.Time{{}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)} {
					e := mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:a", ServerKind: "mcp", ServerID: server.String(), Step: step.String(), Reason: code, OpenedAt: refusedAt, ProviderRefusedAt: refusedAt}}
					cause := alertCause(problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: server.String()}, Part: part, People: 1, Episodes: []mcpconnectionattempts.FailingPerson{e}})
					require.LessOrEqual(t, strings.Count(cause, ". ")+1, 2, cause)
					if len(cause) > len(longest) {
						longest = cause
					}
				}
			}
		}
	}
	// A stopped problem's cause names the refusal's reason, whatever it is.
	for _, refusal := range mcpconnectionattempts.Codes() {
		refusedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		e := mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:a", ServerKind: "mcp", ServerID: server.String(), Step: mcpconnectionattempts.StepMCPRequest.String(), Reason: mcpconnectionattempts.CodeInvalidRemoteSession.String(), OpenedAt: refusedAt, ProviderRefusedAt: refusedAt, ProviderRefusalReason: refusal}}
		p := problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: server.String()}, Part: mcpconnectionattempts.PartServiceSignIn, People: 1, Episodes: []mcpconnectionattempts.FailingPerson{e}}
		require.True(t, stoppedConnections(p))
		cause := alertCause(p)
		require.LessOrEqual(t, strings.Count(cause, ". ")+1, 2, cause)
		if len(cause) > len(longest) {
			longest = cause
		}
	}
	require.LessOrEqual(t, len(longest), 200, longest)
}

// The dashboard's fact line is unchanged by the alert's: it leaves the stage to the catalog's sentence.
func TestFact_DashboardKeepsTheCatalogSentenceAlone(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	n := names{servers: map[string][]repo.ListServerNamesRow{wiki.String(): {{ID: wiki, Name: "Wiki", Kind: "mcp"}}}, people: map[string]person{}}
	e := mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:a", ServerKind: "mcp", ServerID: wiki.String(), Step: mcpconnectionattempts.StepMCPRequest.String(), Reason: mcpconnectionattempts.CodeProviderUnreachable.String()}}
	p := problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: mcpconnectionattempts.PartServer, People: 1, Episodes: []mcpconnectionattempts.FailingPerson{e}}
	m, _ := mcpconnectionattempts.MeaningOf(mcpconnectionattempts.CodeProviderUnreachable.String())
	require.Equal(t, m.WhatHappenedForAdmin, fact(n, p))
	require.Equal(t, "1 people can't connect to Wiki", headline(n, p, scopeName(n, p)))
}
