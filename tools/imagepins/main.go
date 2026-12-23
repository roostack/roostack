// imagepins prints what the images Roostack pins for databases and system
// parts could move to, as the text of an issue, and nothing when they're
// all current. The "Image pins" workflow runs it monthly; it changes no
// file.
package main

import (
	"fmt"

	"roostack.cloud/roostack/internal/generate"
	"roostack.cloud/roostack/internal/registry/updates"
)

// MySQL and MariaDB stay on their long-term-support lines
// (internal/generate/defaults.go).
var pins = []updates.Pin{
	{Name: "DefaultPostgresImage", Ref: generate.DefaultPostgresImage},
	{Name: "DefaultRedisImage", Ref: generate.DefaultRedisImage},
	{Name: "DefaultMySQLImage", Ref: generate.DefaultMySQLImage, Track: "patch"},
	{Name: "DefaultMariaDBImage", Ref: generate.DefaultMariaDBImage, Track: "patch"},
	{Name: "CrowdSecImage", Ref: generate.CrowdSecImage, Track: "minor"},
	{Name: "GlancesImage", Ref: generate.GlancesImage, Track: "minor"},
	{Name: "RestServerImage", Ref: generate.RestServerImage, Track: "minor"},
}

func main() {
	found, skipped := updates.CheckPins(pins, updates.Online{})
	if len(found) > 0 {
		fmt.Print("Newer builds of images pinned in `internal/generate`. To take one, replace the constant's value, run `make generated`, and read the diff. A new database image restarts that database on every lab that upgrades.\n\n")
		for _, u := range found {
			fmt.Printf("**%s**\n\n```\nfrom %s\nto   %s\n```\n\n", u.Name, u.From, u.To)
		}
	}
	if len(skipped) > 0 {
		fmt.Print("Not checked:\n\n")
		for _, s := range skipped {
			fmt.Printf("- %s: %s\n", s.Package, s.Reason)
		}
	}
}
