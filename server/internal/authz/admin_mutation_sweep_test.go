package authz

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// orgAdminChecksOpenToLegacyKeys lists every method that accepts an API key
// at the transport, reaches an org:admin check, and still lets a legacy API key
// through. Require evaluates no grants for a legacy key, so each entry says why
// that is safe. A method that changes how the organization is administered
// does not belong here: it authorizes with RequireOrgAdminMutation, or calls
// RefuseLegacyAPIKey, and the sweep then counts it as refused.
var orgAdminChecksOpenToLegacyKeys = map[string]string{
	"access.getDirectoryReviewSettings":                      "read",
	"access.listDirectoryReviewItems":                        "read",
	"access.listDirectoryRoleMappings":                       "read",
	"access.listResourceAudience":                            "read",
	"access.previewDirectoryRoleSetup":                       "read: computes a plan and saves nothing",
	"aiIntegrations.getAnthropicInferenceConfig":             "read",
	"aiIntegrations.listOrgUnits":                            "read",
	"commandSearch.search":                                   "read",
	"deviceIntegrations.testConnection":                      "read: probes the stored credentials and saves nothing",
	"mcpApproval.getRequest":                                 "read",
	"mcpApproval.listRequests":                               "read",
	"organizationRemoteSessionIssuers.fetchIssuerMetadata":   "read: fetches a discovery document and saves nothing",
	"remoteSessions.commitServerIdentityConfiguration":       "project-tier write: refuses a legacy key on the branch that changes an organization-wide binding (TestCommitServerIdentityConfiguration_LegacyAPIKeyRefusedOnOrgWideBinding)",
	"remoteSessions.getServerIdentityImpact":                 "read: previews a change and saves nothing",
	"risk.compileExpr":                                       "read: compiles an expression and saves nothing",
	"risk.decideRiskPolicyApproval":                          "requires a signed-in session; org:admin only widens what the caller sees",
	"risk.evaluatePromptGuardrail":                           "read: dry run that saves nothing",
	"risk.getCustomDetectionRule":                            "read",
	"risk.getRiskAnalysisStatus":                             "read",
	"risk.getRiskMcpServerCounts":                            "read",
	"risk.getRiskOverview":                                   "read",
	"risk.getRiskPolicy":                                     "read",
	"risk.getRiskPolicyApproval":                             "read; org:admin only widens what the caller sees, and never for a legacy key",
	"risk.getRiskSignals":                                    "read",
	"risk.getRiskUserBreakdown":                              "read",
	"risk.listBuiltinExclusions":                             "read",
	"risk.listCustomDetectionRules":                          "read",
	"risk.listDismissedRiskResults":                          "read",
	"risk.listMCPPlatformToolsets":                           "read",
	"risk.listRiskEvalReviews":                               "read",
	"risk.listRiskExclusions":                                "read",
	"risk.listRiskPolicies":                                  "read",
	"risk.listRiskPoliciesForMcpServer":                      "read",
	"risk.listRiskPolicyApprovals":                           "read; org:admin only widens what the caller sees, and never for a legacy key",
	"risk.listRiskPolicyBypassRequests":                      "read",
	"risk.listRiskResults":                                   "read",
	"risk.listRiskResultsByChat":                             "read",
	"risk.listRiskResultsForAgent":                           "read",
	"risk.listSessionQuarantines":                            "read",
	"risk.suggestCustomDetectionRule":                        "read: drafts a rule and saves nothing",
	"risk.suggestExclusion":                                  "read: drafts an exclusion and saves nothing",
	"risk.suggestRiskPolicy":                                 "read: drafts a policy and saves nothing",
	"risk.testDetectionRule":                                 "read: dry run that saves nothing",
	"spendRules.getSpendRule":                                "read",
	"spendRules.getSpendRulesOverview":                       "read",
	"spendRules.listActorAttributes":                         "read",
	"spendRules.listSpendRuleEvents":                         "read",
	"spendRules.listSpendRules":                              "read",
	"spendRules.previewSpendRule":                            "read: computes a preview and saves nothing",
	"toolsets.listToolsetsForOrg":                            "read; org:admin only skips the per-server filter, which already admits every server for a legacy key, and a project-bound key is limited to its project first",
	"userSessionClients.createUserSessionClient":             "refuses every API key for an organization issuer before the org:admin check",
	"userSessionClients.updateUserSessionClientRedirectURIs": "refuses every API key for an organization issuer before the org:admin check",
}

// TestOrgAdminChecks_ReachableByAPIKeyAreClassified sweeps every Goa method
// that accepts an API key. A method whose handler reaches an org:admin check
// has to refuse a legacy API key, through RequireOrgAdminMutation,
// RefuseLegacyAPIKey or an `if authz.IsLegacyAPIKey(ctx)` guard that returns
// an error, or be listed in orgAdminChecksOpenToLegacyKeys with the reason it
// may stay open. IsLegacyAPIKey alone only classifies the caller, so a use
// that does not return an error does not count.
//
// The sweep reads source, not types: from the handler it follows calls to
// the receiver's methods and the package's functions, and references to
// them (a check passed as a function value). It does not follow calls into
// other packages.
func TestOrgAdminChecks_ReachableByAPIKeyAreClassified(t *testing.T) {
	t.Parallel()

	serverDir := filepath.Join("..", "..")
	methods := apiKeyMethods(t, filepath.Join(serverDir, "gen"))
	require.NotEmpty(t, methods)
	implementers := serviceImplementers(t, filepath.Join(serverDir, "internal"))

	packages := map[string]*sweepPackage{}
	var unclassified, reached []string
	for _, m := range methods {
		impls := implementers[m.importPath]
		if len(impls) == 0 {
			t.Errorf("%s: no implementation of %s found under internal/", m.key(), m.importPath)
			continue
		}
		for _, impl := range impls {
			pkg, ok := packages[impl.dir]
			if !ok {
				pkg = parseSweepPackage(t, impl.dir)
				packages[impl.dir] = pkg
			}
			handler := pkg.method(impl.typeName, m.goName)
			if handler == nil {
				t.Errorf("%s: handler %s.%s not found in %s", m.key(), impl.typeName, m.goName, impl.dir)
				continue
			}
			admin, refuses := pkg.sweep(handler)
			if !admin || refuses {
				continue
			}
			reached = append(reached, m.key())
			if _, ok := orgAdminChecksOpenToLegacyKeys[m.key()]; !ok {
				unclassified = append(unclassified, m.key())
			}
		}
	}

	require.Empty(t, unclassified, "these methods accept an API key and reach an org:admin check, but do not refuse a legacy API key. Authorize a change with RequireOrgAdminMutation; list a read in orgAdminChecksOpenToLegacyKeys with its reason")

	var stale []string
	for key := range orgAdminChecksOpenToLegacyKeys {
		if !slices.Contains(reached, key) {
			stale = append(stale, key)
		}
	}
	slices.Sort(stale)
	require.Empty(t, stale, "these entries no longer accept an API key, reach org:admin, or stay open to a legacy key; remove them")
}

// A handler that refuses a legacy key is not listed, so the sweep must see
// the refusal through the helpers it calls.
func TestOrgAdminChecks_SweepSeesRefusalAndAdminCheck(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	src := `package fixture

type Service struct{}

func (s *Service) Refused(ctx any) error {
	if err := s.authz.RequireOrgAdminMutation(ctx, "org"); err != nil {
		return err
	}
	return nil
}

func (s *Service) Open(ctx any) error {
	return s.require(ctx, managePermission)
}

func (s *Service) Plain(ctx any) error {
	return s.authz.Require(ctx, authz.Org(authz.OrgIDFrom("org")).Read())
}

func (s *Service) Guarded(ctx any) error {
	if authz.IsLegacyAPIKey(ctx) {
		return errForbidden
	}
	return s.authz.Require(ctx, authz.Org(authz.OrgIDFrom("org")).Admin())
}

func (s *Service) Classified(ctx any) error {
	admin, err := s.isAdmin(ctx)
	if err != nil || !admin {
		return err
	}
	return nil
}

func (s *Service) isAdmin(ctx any) (bool, error) {
	if authz.IsLegacyAPIKey(ctx) {
		return false, nil
	}
	return s.authz.Decide(ctx, authz.Org(authz.OrgIDFrom("org")).Admin())
}

func (s *Service) require(ctx any, permission func(authz.OrgRef) authz.Check) error {
	return nil
}

func managePermission(org authz.OrgRef) authz.Check {
	return org.Admin()
}
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "fixture.go"), []byte(src), 0o600))
	pkg := parseSweepPackage(t, dir)

	admin, refuses := pkg.sweep(pkg.method("Service", "Refused"))
	require.False(t, admin)
	require.True(t, refuses)

	admin, refuses = pkg.sweep(pkg.method("Service", "Open"))
	require.True(t, admin)
	require.False(t, refuses)

	admin, refuses = pkg.sweep(pkg.method("Service", "Plain"))
	require.False(t, admin)
	require.False(t, refuses)

	admin, refuses = pkg.sweep(pkg.method("Service", "Guarded"))
	require.True(t, admin)
	require.True(t, refuses, "a guard that returns an error refuses the key")

	admin, refuses = pkg.sweep(pkg.method("Service", "Classified"))
	require.True(t, admin)
	require.False(t, refuses, "a guard that only returns false classifies the key and does not refuse it")
}

type apiKeyMethod struct {
	// service is the Goa service name, such as "mcpApproval".
	service string

	// method is the Goa method name, such as "recordDecision".
	method string

	// goName is the name of the Service interface method the endpoint calls.
	goName string

	// importPath is the import path of the generated service package.
	importPath string
}

func (m apiKeyMethod) key() string {
	return m.service + "." + m.method
}

// endpointDoc matches the comment Goa writes above each endpoint constructor.
var endpointDoc = regexp.MustCompile(`calls\s+the\s+method\s+"(\w+)"\s+of\s+service\s+"(\w+)"`)

// apiKeyMethods returns every generated endpoint whose security accepts the
// apikey scheme.
func apiKeyMethods(t *testing.T, genDir string) []apiKeyMethod {
	t.Helper()

	entries, err := os.ReadDir(genDir)
	require.NoError(t, err)

	var methods []apiKeyMethod
	for _, entry := range entries {
		path := filepath.Join(genDir, entry.Name(), "endpoints.go")
		if !entry.IsDir() || !fileExists(path) {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments)
		require.NoError(t, err)

		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Recv != nil || fn.Doc == nil || !strings.HasSuffix(fn.Name.Name, "Endpoint") {
				continue
			}
			match := endpointDoc.FindStringSubmatch(fn.Doc.Text())
			if match == nil || !acceptsAPIKey(fn.Body) {
				continue
			}
			goName := lastServiceCall(fn.Body)
			if goName == "" {
				t.Errorf("%s: %s does not call its service method", path, fn.Name.Name)
				continue
			}
			methods = append(methods, apiKeyMethod{
				service:    match[2],
				method:     match[1],
				goName:     goName,
				importPath: "github.com/speakeasy-api/gram/server/gen/" + entry.Name(),
			})
		}
	}

	return methods
}

func acceptsAPIKey(body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if ok && lit.Kind == token.STRING && lit.Value == `"apikey"` {
			found = true
		}
		return !found
	})
	return found
}

// lastServiceCall returns the method the endpoint calls on its service, s.
func lastServiceCall(body *ast.BlockStmt) string {
	name := ""
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if recv, ok := sel.X.(*ast.Ident); ok && recv.Name == "s" {
			name = sel.Sel.Name
		}
		return true
	})
	return name
}

type serviceImplementer struct {
	// dir is the package directory that declares the implementation.
	dir string

	// typeName is the type that implements the generated Service.
	typeName string
}

// serviceImplementers finds the type behind each generated Service under
// internalDir, by generated package import path. It reads the
// `var _ gen.Service = (*T)(nil)` assertion, and for a service without one the
// `gen.NewEndpoints(service)` call in a function that takes service as *T.
func serviceImplementers(t *testing.T, internalDir string) map[string][]serviceImplementer {
	t.Helper()

	found := map[string][]serviceImplementer{}
	add := func(importPath string, impl serviceImplementer) {
		if importPath != "" && impl.typeName != "" && !slices.Contains(found[importPath], impl) {
			found[importPath] = append(found[importPath], impl)
		}
	}

	err := filepath.WalkDir(internalDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		if !bytes.Contains(src, []byte(".Service = (*")) && !bytes.Contains(src, []byte(".NewEndpoints(")) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", path, err)
		}

		imports := map[string]string{}
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return fmt.Errorf("unquote import in %s: %w", path, err)
			}
			// Goa names a generated package after its directory with the
			// underscores removed.
			name := strings.ReplaceAll(filepath.Base(importPath), "_", "")
			if spec.Name != nil {
				name = spec.Name.Name
			}
			imports[name] = importPath
		}
		dir := filepath.Dir(path)

		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				if decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Values) != 1 {
						continue
					}
					iface, ok := value.Type.(*ast.SelectorExpr)
					if !ok || iface.Sel.Name != "Service" {
						continue
					}
					if pkgIdent, ok := iface.X.(*ast.Ident); ok {
						add(imports[pkgIdent.Name], serviceImplementer{dir: dir, typeName: assertedType(value.Values[0])})
					}
				}
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				ast.Inspect(decl.Body, func(n ast.Node) bool {
					call, ok := n.(*ast.CallExpr)
					if !ok || len(call.Args) != 1 {
						return true
					}
					sel, ok := call.Fun.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "NewEndpoints" {
						return true
					}
					pkgIdent, ok := sel.X.(*ast.Ident)
					arg, argOK := call.Args[0].(*ast.Ident)
					if ok && argOK {
						add(imports[pkgIdent.Name], serviceImplementer{dir: dir, typeName: paramType(decl, arg.Name)})
					}
					return true
				})
			}
		}
		return nil
	})
	require.NoError(t, err)

	return found
}

// paramType returns T when fn takes name as *T or T.
func paramType(fn *ast.FuncDecl, name string) string {
	for _, field := range fn.Type.Params.List {
		for _, ident := range field.Names {
			if ident.Name != name {
				continue
			}
			expr := field.Type
			if star, ok := expr.(*ast.StarExpr); ok {
				expr = star.X
			}
			if typ, ok := expr.(*ast.Ident); ok {
				return typ.Name
			}
		}
	}
	return ""
}

// assertedType returns T from `(*T)(nil)`.
func assertedType(expr ast.Expr) string {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return ""
	}
	paren, ok := call.Fun.(*ast.ParenExpr)
	if !ok {
		return ""
	}
	star, ok := paren.X.(*ast.StarExpr)
	if !ok {
		return ""
	}
	ident, ok := star.X.(*ast.Ident)
	if !ok {
		return ""
	}
	return ident.Name
}

type sweepPackage struct {
	// funcs holds the package's functions and methods by name. Methods of
	// different types can share a name, so a name maps to every declaration.
	funcs map[string][]*ast.FuncDecl
}

func parseSweepPackage(t *testing.T, dir string) *sweepPackage {
	t.Helper()

	entries, err := os.ReadDir(dir)
	require.NoError(t, err)

	pkg := &sweepPackage{funcs: map[string][]*ast.FuncDecl{}}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				pkg.funcs[fn.Name.Name] = append(pkg.funcs[fn.Name.Name], fn)
			}
		}
	}

	return pkg
}

// method returns the method name declared on typeName, or nil.
func (p *sweepPackage) method(typeName, name string) *ast.FuncDecl {
	for _, fn := range p.funcs[name] {
		if receiverType(fn) == typeName {
			return fn
		}
	}
	return nil
}

// legacyKeyRefusals are the authz calls that refuse a legacy API key.
var legacyKeyRefusals = []string{"RequireOrgAdminMutation", "RefuseLegacyAPIKey"}

// sweep reports whether handler reaches an org:admin check, through calls
// and function references, and whether it reaches a legacy key refusal
// through calls.
func (p *sweepPackage) sweep(handler *ast.FuncDecl) (admin bool, refuses bool) {
	referenced := map[*ast.FuncDecl]bool{}
	called := map[*ast.FuncDecl]bool{}
	p.walk(handler, true, referenced, called)

	for fn := range referenced {
		admin = admin || checksOrgAdmin(fn)
	}
	for fn := range called {
		refuses = refuses || callsAny(fn, legacyKeyRefusals) || guardsLegacyKey(fn)
	}
	return admin, refuses
}

// guardsLegacyKey reports whether fn has `if IsLegacyAPIKey(ctx) { ... }`
// whose body returns an error, the last result not being nil. A guard that
// returns a plain value, such as false, classifies the caller and leaves
// enforcement to whoever reads that value, which the sweep cannot verify.
func guardsLegacyKey(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		stmt, ok := n.(*ast.IfStmt)
		if !ok || !isCallTo(stmt.Cond, "IsLegacyAPIKey") {
			return !found
		}
		for _, inner := range stmt.Body.List {
			ret, ok := inner.(*ast.ReturnStmt)
			if !ok || len(ret.Results) == 0 {
				continue
			}
			last, isIdent := ret.Results[len(ret.Results)-1].(*ast.Ident)
			if !isIdent || last.Name != "nil" {
				found = true
			}
		}
		return !found
	})
	return found
}

func isCallTo(expr ast.Expr, name string) bool {
	call, ok := expr.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fun := call.Fun.(type) {
	case *ast.SelectorExpr:
		return fun.Sel.Name == name
	case *ast.Ident:
		return fun.Name == name
	}
	return false
}

// walk marks fn reached, and called when every step from the handler to it
// was a call.
func (p *sweepPackage) walk(fn *ast.FuncDecl, viaCalls bool, referenced, called map[*ast.FuncDecl]bool) {
	if referenced[fn] && (called[fn] || !viaCalls) {
		return
	}
	referenced[fn] = true
	if viaCalls {
		called[fn] = true
	}

	recv := receiverName(fn)
	callees := map[ast.Node]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if call, ok := n.(*ast.CallExpr); ok {
			callees[call.Fun] = true
		}
		return true
	})

	selectors := map[*ast.Ident]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.SelectorExpr:
			selectors[node.Sel] = true
			if x, ok := node.X.(*ast.Ident); ok && recv != "" && x.Name == recv {
				for _, next := range p.funcs[node.Sel.Name] {
					if receiverType(next) == receiverType(fn) {
						p.walk(next, viaCalls && callees[node], referenced, called)
					}
				}
			}
		case *ast.Ident:
			if selectors[node] {
				return true
			}
			for _, next := range p.funcs[node.Name] {
				if next.Recv == nil {
					p.walk(next, viaCalls && callees[node], referenced, called)
				}
			}
		}
		return true
	})
}

// checksOrgAdmin reports whether fn builds an org:admin check: org.Admin()
// or the method value authz.OrgRef.Admin.
// isOrgAdminMethod reports whether an OrgRef method asks for org:admin.
// AdminRead asks for org:admin everywhere but the read-only demo, so a
// handler that calls it still reaches the org:admin check.
func isOrgAdminMethod(name string) bool {
	return name == "Admin" || name == "AdminRead"
}

func checksOrgAdmin(fn *ast.FuncDecl) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if ok && isOrgAdminMethod(sel.Sel.Name) && len(node.Args) == 0 {
				found = true
			}
		case *ast.SelectorExpr:
			if !isOrgAdminMethod(node.Sel.Name) {
				return true
			}
			if ref, ok := node.X.(*ast.SelectorExpr); ok && ref.Sel.Name == "OrgRef" {
				found = true
			}
		}
		return !found
	})
	return found
}

func callsAny(fn *ast.FuncDecl, names []string) bool {
	found := false
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return !found
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			found = found || slices.Contains(names, fun.Sel.Name)
		case *ast.Ident:
			found = found || slices.Contains(names, fun.Name)
		}
		return !found
	})
	return found
}

func receiverName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 || len(fn.Recv.List[0].Names) == 0 {
		return ""
	}
	return fn.Recv.List[0].Names[0].Name
}

func receiverType(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	expr := fn.Recv.List[0].Type
	if star, ok := expr.(*ast.StarExpr); ok {
		expr = star.X
	}
	if ident, ok := expr.(*ast.Ident); ok {
		return ident.Name
	}
	return ""
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
