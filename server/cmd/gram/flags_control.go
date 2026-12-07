package gram

import "github.com/urfave/cli/v2"

const controlDebugEndpointsFlag = "control-debug-endpoints"

// controlDebugEndpointsCLIFlag opts the control server into pprof and the forced-panic route.
func controlDebugEndpointsCLIFlag() cli.Flag {
	return &cli.BoolFlag{
		Name:    controlDebugEndpointsFlag,
		Usage:   "Expose /debug/pprof and POST /panic on the control server. Off by default; enable only for short debugging sessions.",
		EnvVars: []string{"GRAM_CONTROL_DEBUG_ENDPOINTS"},
		Value:   false,
	}
}
