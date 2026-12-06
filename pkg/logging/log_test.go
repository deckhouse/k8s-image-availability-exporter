package logging

import (
	"io"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func TestPrometheusHook(t *testing.T) {
	hook := NewPrometheusHook()
	t.Cleanup(func() { prometheus.Unregister(hook.counter) })
	require.Equal(t, logrus.AllLevels, hook.Levels())

	logger := logrus.New()
	logger.Out = io.Discard
	logger.AddHook(hook)

	logger.Warn("first")
	logger.Warn("second")
	logger.Error("third")
	logger.Debug("not logged at the default level")

	require.InDelta(t, 2, testutil.ToFloat64(hook.counter.WithLabelValues("warning")), 0)
	require.InDelta(t, 1, testutil.ToFloat64(hook.counter.WithLabelValues("error")), 0)
	require.InDelta(t, 0, testutil.ToFloat64(hook.counter.WithLabelValues("debug")), 0)
}
