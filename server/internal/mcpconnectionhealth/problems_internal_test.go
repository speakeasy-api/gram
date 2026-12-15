package mcpconnectionhealth

import (
	"context"
	"errors"
	"fmt"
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

// A staff alert states where a problem fails, gives the catalog's advice for a shared reason and
// otherwise names a contact, and keeps the dashboard's word on connections that stopped after use.
func TestAlertText_StageAdviceAndContact(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	n := names{servers: map[string][]repo.ListServerNamesRow{wiki.String(): {{ID: wiki, Name: "`_wiki_`", Kind: "mcp"}}}, people: map[string]person{}}
	ep := func(subject string, step mcpconnectionattempts.Step, reason mcpconnectionattempts.Code) mcpconnectionattempts.FailingPerson {
		return mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: subject, ServerKind: "mcp", ServerID: wiki.String(), Step: step.String(), Reason: reason.String(), OpeningReason: reason.String()}}
	}
	onWiki := func(part mcpconnectionattempts.Part, who mcpconnectionattempts.WhoFixes, episodes ...mcpconnectionattempts.FailingPerson) problems.Problem {
		return problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: part, WhoFixes: who, People: len(episodes), Episodes: episodes}
	}
	meaning := func(code mcpconnectionattempts.Code) mcpconnectionattempts.Meaning {
		m, ok := mcpconnectionattempts.MeaningOf(code.String())
		require.True(t, ok)
		return m
	}
	unreachable := meaning(mcpconnectionattempts.CodeProviderUnreachable)

	signIn := alertText(n, onWiki(mcpconnectionattempts.PartServiceSignIn, unreachable.WhoFixes,
		ep("user:a", mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderUnreachable), ep("user:b", mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderUnreachable)), true)
	request := alertText(n, onWiki(mcpconnectionattempts.PartServer, unreachable.WhoFixes,
		ep("user:a", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnreachable), ep("user:b", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnreachable)), true)
	require.Contains(t, signIn, "Signing in to the service fails.")
	require.Contains(t, request, "Requests to this server are failing. "+unreachable.WhatHappenedForAdmin)
	require.NotEqual(t, signIn, request, "the stage tells the two apart")
	require.True(t, strings.HasPrefix(request, "2 people can't connect to this server. "), "the alert's title names the server")

	limited := alertText(n, onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoProvider,
		ep("user:a", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited), ep("user:b", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited)), true)
	require.True(t, strings.HasSuffix(limited, " Advice to people: "+meaning(mcpconnectionattempts.CodeProviderRateLimited).WhatToDo), limited)
	require.NotContains(t, limited, "Point of contact")

	mixed := alertText(n, onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoProvider,
		ep("user:a", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderRateLimited), ep("user:b", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnreachable)), true)
	require.True(t, strings.HasSuffix(mixed, " Point of contact: "+mcpconnectionattempts.WhoProvider.Contact()+"."), mixed)
	require.NotContains(t, mixed, "Advice to people")

	stopped := onWiki(mcpconnectionattempts.PartAppSignIn, mcpconnectionattempts.WhoPerson,
		ep("user:a", mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInvalidRemoteSession), ep("user:b", mcpconnectionattempts.StepInboundToken, mcpconnectionattempts.CodeInvalidRemoteSession))
	require.True(t, stoppedConnections(stopped))
	stoppedText := alertText(n, stopped, true)
	require.True(t, strings.HasSuffix(stoppedText, AdminLookAdvice), stoppedText)
	require.NotContains(t, stoppedText, "Point of contact")
	require.NotContains(t, stoppedText, "Advice to people")
	require.Contains(t, stoppedText, "`_wiki_`", "the fact names the server as code")

	elsewhere := alertText(n, onWiki(mcpconnectionattempts.PartServer, mcpconnectionattempts.WhoProvider, ep("user:a", mcpconnectionattempts.StepMCPRequest, mcpconnectionattempts.CodeProviderUnreachable)), false)
	require.True(t, strings.HasPrefix(elsewhere, "1 people can't connect to `_wiki_`. "), "without the server in the title, it is named")

	service := alertText(n, problems.Problem{Rule: problems.RuleSameService, Scope: problems.Scope{Kind: problems.ScopeService, Key: "https://auth.example.com"}, Part: mcpconnectionattempts.PartServiceSignIn, WhoFixes: mcpconnectionattempts.WhoProvider, People: 1,
		Episodes: []mcpconnectionattempts.FailingPerson{ep("user:a", mcpconnectionattempts.StepProviderToken, mcpconnectionattempts.CodeProviderUnreachable)}}, false)
	require.Contains(t, service, "`auth.example.com`", "a host is code")
}

// The dashboard's fact line is unchanged by the alert's: it leaves the stage to the catalog's sentence.
func TestFact_DashboardKeepsTheCatalogSentenceAlone(t *testing.T) {
	t.Parallel()
	wiki := uuid.New()
	n := names{servers: map[string][]repo.ListServerNamesRow{wiki.String(): {{ID: wiki, Name: "Wiki", Kind: "mcp"}}}, people: map[string]person{}}
	e := mcpconnectionattempts.FailingPerson{Episode: mcpconnectionattempts.Episode{SubjectURN: "user:a", ServerKind: "mcp", ServerID: wiki.String(), Step: mcpconnectionattempts.StepMCPRequest.String(), Reason: mcpconnectionattempts.CodeProviderUnreachable.String()}}
	p := problems.Problem{Rule: problems.RuleSameServer, Scope: problems.Scope{Kind: problems.ScopeServer, Key: wiki.String()}, Part: mcpconnectionattempts.PartServer, People: 1, Episodes: []mcpconnectionattempts.FailingPerson{e}}
	m, _ := mcpconnectionattempts.MeaningOf(mcpconnectionattempts.CodeProviderUnreachable.String())
	require.Equal(t, m.WhatHappenedForAdmin, fact(n, p, false))
	require.Equal(t, "Requests to this server are failing. "+m.WhatHappenedForAdmin, fact(n, p, true))
}
