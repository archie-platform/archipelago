// Command alertmanager is the Alertmanager connector: it turns the webhook
// notifications Alertmanager sends into one typed alert event per alert.
package main

import "github.com/archie-platform/archipelago/sdk/connector"

func main() {
	connector.Serve(func(connector.Config) (connector.Connector, error) {
		return alertmanager{}, nil
	})
}
