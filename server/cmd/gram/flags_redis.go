package gram

import "github.com/urfave/cli/v2"

func redisFlags() []cli.Flag {
	return []cli.Flag{
		&cli.StringFlag{
			Name:    "redis-cache-addr",
			Usage:   "Address of the redis cache server",
			EnvVars: []string{"GRAM_REDIS_CACHE_ADDR"},
		},
		&cli.StringFlag{
			Name:    "redis-cache-password",
			Usage:   "Password for the redis cache server",
			EnvVars: []string{"GRAM_REDIS_CACHE_PASSWORD"},
		},
		redisCacheCAFlag(),
		&cli.BoolFlag{
			Name:    "redis-enable-tracing",
			Usage:   "Enable tracing for the redis cache server",
			Value:   false,
			EnvVars: []string{"GRAM_REDIS_ENABLE_TRACING"},
		},
	}
}

// redisCacheCAFlag is the PEM CA of the redis cache server. Unset means
// plaintext; set means TLS that trusts only this CA, and a set value that is
// empty or not a PEM certificate fails startup.
func redisCacheCAFlag() cli.Flag {
	return &cli.StringFlag{
		Name:    "redis-cache-ca",
		Usage:   "PEM CA certificate(s) of the redis cache server. When set, connections use TLS verified against it",
		EnvVars: []string{"GRAM_REDIS_CACHE_CA"},
	}
}

// redisCacheCA returns the configured redis cache CA, or nil when it is not
// configured. A flag or environment variable that is set to an empty value
// counts as configured, so it fails startup instead of meaning plaintext.
func redisCacheCA(c *cli.Context) *string {
	if !c.IsSet("redis-cache-ca") {
		return nil
	}
	return new(c.String("redis-cache-ca"))
}
