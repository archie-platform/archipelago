// Command servicenow is the ServiceNow connector: it records incidents and
// change requests on one instance, hears change approvals and rejections back
// as events, and answers the CMDB and change-calendar lookups. Each area of
// ServiceNow lives in its own file: client, incident, change, cmdb, calendar.
package main

import "github.com/archie-platform/archipelago/sdk/connector"

func main() {
	connector.Serve(func(cfg connector.Config) (connector.Connector, error) {
		return newServiceNow(cfg)
	})
}
