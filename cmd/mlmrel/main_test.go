package main

import (
	"flag"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUpstreamOnlyNeedsUpstream(t *testing.T) {
	parse := func(args ...string) (*options, error) {
		fs := flag.NewFlagSet(appName, flag.ContinueOnError)
		return parseOptions(fs, append([]string{appName}, args...))
	}

	opts, err := parse("-upstream-only", "-upstream", "moqt://localhost:4443")
	require.NoError(t, err)
	require.True(t, opts.upstreamOnly)

	_, err = parse("-upstream-only")
	require.ErrorContains(t, err, "-upstream-only needs -upstream")

	opts, err = parse()
	require.NoError(t, err)
	require.False(t, opts.upstreamOnly)
}
