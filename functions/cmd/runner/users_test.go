package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/speakeasy-api/gram/functions/internal/isolation"
)

func TestCheckUserFlags(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		euid     int
		runner   string
		function string
		wantErr  string
	}{
		{name: "non-root without flags", euid: 10000, runner: "", function: "", wantErr: ""},
		{name: "non-root with -user", euid: 10000, runner: "gram", function: "", wantErr: "need the runner to start as root"},
		{name: "non-root with -function-user", euid: 10000, runner: "", function: "gram-fn", wantErr: "need the runner to start as root"},
		{name: "non-root with both", euid: 10000, runner: "gram", function: "gram-fn", wantErr: "need the runner to start as root"},
		{name: "root with both", euid: 0, runner: "gram", function: "gram-fn", wantErr: ""},
		{name: "root without flags", euid: 0, runner: "", function: "", wantErr: "refusing to run as root"},
		{name: "root without -function-user", euid: 0, runner: "gram", function: "", wantErr: "refusing to run as root"},
		{name: "root with the same user twice", euid: 0, runner: "gram", function: "gram", wantErr: "must differ"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkUserFlags(tc.euid, tc.runner, tc.function)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

func TestCheckIdentities(t *testing.T) {
	t.Parallel()

	runner := isolation.Identity{UID: 10000, GID: 10000}
	function := isolation.Identity{UID: 10001, GID: 10001}

	cases := []struct {
		name     string
		runner   isolation.Identity
		function isolation.Identity
		wantErr  string
	}{
		{name: "separate users", runner: runner, function: function, wantErr: ""},
		{name: "root runner uid", runner: isolation.Identity{UID: 0, GID: 10000}, function: function, wantErr: "runner user must not be root"},
		{name: "root runner gid", runner: isolation.Identity{UID: 10000, GID: 0}, function: function, wantErr: "runner user must not be root"},
		{name: "root function uid", runner: runner, function: isolation.Identity{UID: 0, GID: 10001}, wantErr: "function user must not be root"},
		{name: "root function gid", runner: runner, function: isolation.Identity{UID: 10001, GID: 0}, wantErr: "function user must not be root"},
		{name: "shared uid", runner: runner, function: isolation.Identity{UID: 10000, GID: 10001}, wantErr: "different uids and gids"},
		{name: "shared gid", runner: runner, function: isolation.Identity{UID: 10001, GID: 10000}, wantErr: "different uids and gids"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			err := checkIdentities(tc.runner, tc.function)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
