// Probe the published ports, not the temporary servers used by image entrypoints.
package main

import (
	"context"
	"crypto/tls"
	"os"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/jackc/pgx/v5"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()

	pg, err := pgx.Connect(ctx, os.Getenv("GRAM_DATABASE_URL"))
	if err != nil || pg.Ping(ctx) != nil {
		os.Exit(1)
	}
	_ = pg.Close(ctx)

	// zero:tls installs the guest CA in the system trust store.
	ch, err := clickhouse.Open(&clickhouse.Options{
		Addr: []string{"127.0.0.1:9440"},
		TLS:  &tls.Config{ServerName: "localhost", MinVersion: tls.VersionTLS12},
		Auth: clickhouse.Auth{Database: "gram", Username: os.Getenv("CLICKHOUSE_USERNAME"), Password: os.Getenv("CLICKHOUSE_PASSWORD")},
	})
	if err != nil || ch.Ping(ctx) != nil {
		os.Exit(1)
	}
	_ = ch.Close()
}
