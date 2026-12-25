package generate

import (
	"fmt"

	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/quadlet"
)

// Existing services (SPEC.md §8.6): in place of a container, a socket
// where its port would be published and a forwarder that passes each
// connection on to where the service is on the home network. Everything
// else (Caddy, the controller's proxying, serving at home, DNS,
// certificates, monitoring) sees an ordinary port.

// SocketProxy is the forwarder: part of Debian's systemd package.
const SocketProxy = "/usr/lib/systemd/systemd-socket-proxyd"

// SocketsDropIns is the folder, in config.Paths.UserUnitDir(), of the
// files that have the roostack user's systemd open the sockets as it
// starts, without Roostack.
const SocketsDropIns = "sockets.target.d"

// existingUnit is the name an existing service's units share.
func existingUnit(svc, route string) string { return "roostack-" + svc + "-" + route }

// userUnit is a unit's file, before it's written out.
type userUnit struct {
	name string
	u    *quadlet.Unit
}

// addUserUnits checks units and adds them to the output.
func (g *gen) addUserUnits(units ...userUnit) error {
	for _, f := range units {
		if err := f.u.Validate(); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		g.out.UserUnits = append(g.out.UserUnits, File{Name: f.name, Content: f.u.String()})
	}
	return nil
}

// forwarder generates the units that pass visitors on to the address to.
func (g *gen) forwarder(to string) error {
	for name := range g.pkg.Routes {
		port := g.ctx.Routes[name].Port
		if port == 0 {
			return fmt.Errorf("routes.%s: no host port allocated (run roostack apply)", name)
		}
		unit := existingUnit(g.name, name)

		var socket quadlet.Unit
		socket.Section("Unit").Add("Description", fmt.Sprintf("Roostack %s: passes visitors on to %s", g.name, to))
		s := socket.Section("Socket")
		for _, addr := range g.publishAddrs(name) {
			s.Add("ListenStream", fmt.Sprintf("%s:%d", addr, port))
		}
		// At boot, the address on Roostack's network may come later.
		s.Add("FreeBind", "yes")
		s.Add("NoDelay", "yes")

		var service quadlet.Unit
		us := service.Section("Unit")
		us.Add("Description", fmt.Sprintf("Roostack %s: passing visitors on to %s", g.name, to))
		us.Add("Requires", unit+".socket")
		us.Add("After", unit+".socket")
		ss := service.Section("Service")
		ss.Add("Slice", ServiceSlice(g.name))
		// Started by the first visitor, and stopped when nobody has used
		// it for a while.
		ss.Add("ExecStart", fmt.Sprintf("%s --connections-max=1024 --exit-idle-time=5min %s", SocketProxy, to))
		ss.Add("NoNewPrivileges", "yes")
		ss.Add("MemoryDenyWriteExecute", "yes")
		ss.Add("RestrictAddressFamilies", "AF_UNIX AF_INET AF_INET6")

		var boot quadlet.Unit
		boot.Section("Unit").Add("Wants", unit+".socket")
		if err := g.addUserUnits(userUnit{unit + ".socket", &socket}, userUnit{unit + ".service", &service},
			userUnit{SocketsDropIns + "/" + unit + ".conf", &boot}); err != nil {
			return err
		}
		g.out.Units = append(g.out.Units, unit+".socket")
	}
	return nil
}

// Unforward takes an existing service's forwarder out of its output, when
// its server won't connect to where it is (node's existing.go). Its
// address stays, and shows Roostack's page saying it isn't answering.
func Unforward(o *Output) { o.UserUnits, o.Units = nil, nil }

// selfSigned says whether a route's upstream answers HTTPS with a
// certificate Caddy won't check: the package says so, or it's an existing
// service on HTTPS.
func (g *gen) selfSigned(r *pkgspec.Route) bool {
	return r.SelfSigned || g.inst.Existing != nil && g.inst.Existing.HTTPS()
}
