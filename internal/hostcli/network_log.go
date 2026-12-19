package hostcli

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

const (
	infoLevel              = "INFO"
	networkLogTarget       = "k8labs::network"
	networkSelectedMessage = "network selected"
	networkLogStampLayout  = "2006-01-02T15:04:05.000000Z"
)

type networkSelectedEvent struct {
	Timestamp string                `json:"timestamp"`
	Level     string                `json:"level"`
	Fields    networkSelectedFields `json:"fields"`
	Target    string                `json:"target"`
}

type networkSelectedFields struct {
	Message string `json:"message"`
	Cluster string `json:"cluster"`
	Bridge  string `json:"bridge"`
}

func networkLogger(c *cobra.Command) func(cluster, bridge string) {
	if flagBool(c, "quiet") {
		return nil
	}

	jsonMode := flagBool(c, jsonFormat)

	return func(cluster, bridge string) {
		stamp := time.Now().UTC().Format(networkLogStampLayout)
		if jsonMode {
			encoded, _ := json.Marshal(networkSelectedEvent{
				Timestamp: stamp,
				Level:     infoLevel,
				Fields: networkSelectedFields{
					Message: networkSelectedMessage,
					Cluster: cluster,
					Bridge:  bridge,
				},
				Target: networkLogTarget,
			})
			_, _ = fmt.Fprintln(c.ErrOrStderr(), string(encoded))

			return
		}

		_, _ = fmt.Fprintf(
			c.ErrOrStderr(),
			"%s  %s %s cluster=%q bridge=%s\n",
			stamp,
			infoLevel,
			networkSelectedMessage,
			cluster,
			bridge,
		)
	}
}
