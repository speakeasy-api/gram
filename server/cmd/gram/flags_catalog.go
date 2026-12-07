package gram

import "github.com/urfave/cli/v2"

// defaultCatalogDomain is the domain the hosted MCP catalog serves on. Its
// subdomains are catalog servers too.
const defaultCatalogDomain = "catalog.speakeasy.com"

func internalCatalogFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "remote-mcp-catalog-ilb-cidr",
		Usage:   "Private IPv4 /32 permitted for MCP catalog clients; empty disables access",
		EnvVars: []string{"GRAM_REMOTE_MCP_CATALOG_ILB_CIDR"},
	}
}

func internalCatalogDomainFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "remote-mcp-catalog-domain",
		Usage:   "Domain whose name and subdomains may reach the MCP catalog address, over HTTPS on port 443 only",
		EnvVars: []string{"GRAM_REMOTE_MCP_CATALOG_DOMAIN"},
		Value:   defaultCatalogDomain,
	}
}
