package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"roostack.cloud/roostack/internal/importer"
	"roostack.cloud/roostack/internal/kept"
	"roostack.cloud/roostack/internal/parked"
	"roostack.cloud/roostack/internal/usererr"
)

// The old app's keys (SPEC.md §8.4, "The old app's keys"). Each is kept
// from when it's given until the switch as a Podman secret of its own
// (roostack-<service>-<setting>.incoming), as the data's copy waits in
// <folder>.incoming; the switch makes it the service's, with the one before
// kept under the same ending as the data set aside, so that the two go back
// together.

// keyStaging ends the name of a key waiting for the switch.
const keyStaging = ".incoming"

// importKeysOf are the keys that may be brought into a service.
func (x localImports) importKeysOf(ctx context.Context, service string) ([]importer.Key, error) {
	v, err := x.Import(ctx, service)
	return v.Plan.Keys, err
}

func (x localImports) SetImportKeys(ctx context.Context, service string, keys map[string]string) error {
	if x.n.Secrets == nil {
		return usererr.New("Keys can't be brought into services on that server.")
	}
	if x.importBusy(service) {
		return usererr.New("Wait for the check or copy to finish, or stop it, first.")
	}
	can, err := x.importKeysOf(ctx, service)
	if err != nil {
		return err
	}
	// All of them are read before any is kept.
	values := map[string]string{}
	for setting, pasted := range keys {
		i := slices.IndexFunc(can, func(k importer.Key) bool { return k.Setting == setting })
		if i < 0 {
			return usererr.New("There's no key called %s to bring.", setting)
		}
		if pasted == "" {
			continue
		}
		if values[setting], err = can[i].Value(pasted); err != nil {
			return usererr.New("Roostack can't use that %s: %v.", can[i].Env, err)
		}
	}
	for _, setting := range slices.Sorted(maps.Keys(keys)) {
		name := SecretName(service, setting) + keyStaging
		if v, given := values[setting]; given {
			err = x.n.Secrets.Replace(ctx, name, []byte(v))
		} else {
			err = x.n.Secrets.Remove(ctx, name)
		}
		if err != nil {
			return err
		}
	}
	return x.updateImport(ctx, service, func(st *ImportState) error {
		st.Keys = slices.DeleteFunc(slices.Clone(st.Keys), func(k string) bool { _, changed := keys[k]; return changed })
		st.Keys = append(st.Keys, slices.Sorted(maps.Keys(values))...)
		slices.Sort(st.Keys)
		st.Check = nil
		return nil
	})
}

// commitKeys makes the keys given the service's, keeping the ones before
// under suffix. If one can't be, the ones before it go back.
func (x localImports) commitKeys(ctx context.Context, service string, keys []string, suffix string) error {
	for _, k := range keys {
		name := SecretName(service, k)
		v, err := x.n.Secrets.Read(ctx, name+keyStaging)
		if err == nil {
			err = x.n.keepSecretForOlder(ctx, service, name)
		}
		if err == nil {
			err = swapSecret(ctx, x.n.Secrets, name, v, name+suffix)
		}
		if err != nil {
			return errors.Join(fmt.Errorf("putting the old %s in place: %w", k, err),
				x.n.putBackSecrets(ctx, service, suffix, ""))
		}
	}
	return nil
}

// finishKeys forgets the keys that waited for the switch, and the ones
// before unless the data they belong to is kept.
func (x localImports) finishKeys(ctx context.Context, service string, dataKept bool, suffix string) {
	endings := []string{keyStaging}
	if !dataKept && suffix != "" {
		endings = append(endings, suffix)
	}
	for _, e := range endings {
		if err := x.n.removeSecretsEnding(ctx, service, e); err != nil {
			x.n.Log.Warn("removing keys no longer needed", "service", service, "err", err)
		}
	}
}

// swapSecret gives a secret a new value, keeping the one it had as kept
// (none, if it had none).
func swapSecret(ctx context.Context, store SecretStore, name string, value []byte, kept string) error {
	have, err := store.List(ctx)
	if err != nil {
		return err
	}
	if have[name] {
		old, err := store.Read(ctx, name)
		if err != nil {
			return err
		}
		if err := store.Replace(ctx, kept, old); err != nil {
			return err
		}
	}
	return store.Replace(ctx, name, value)
}

// keepSecretForOlder keeps a secret's value, before it changes, for the
// service's kept copies that have none of their own: until now, that meant
// they were made with the one in use.
func (n *Local) keepSecretForOlder(ctx context.Context, service, name string) error {
	have, err := n.Secrets.List(ctx)
	if err != nil || !have[name] {
		return err
	}
	copies, err := n.keptCopies()
	if err != nil {
		return err
	}
	for _, c := range copies {
		if c.Service != service || !c.Whole || !c.Why.CanGoBack() {
			continue
		}
		f, _ := kept.Parse(c.Paths[0])
		older := name + strings.TrimPrefix(f.Path, f.Of)
		if have[older] {
			continue
		}
		v, err := n.Secrets.Read(ctx, name)
		if err != nil {
			return err
		}
		if err := n.Secrets.Replace(ctx, older, v); err != nil {
			return err
		}
	}
	return nil
}

// secretsEnding are a service's secrets kept under an ending, by the name
// they're kept for: only its own settings', so that another service's
// whose name starts with this one's are never taken for them.
func (n *Local) secretsEnding(ctx context.Context, service, ending string) (map[string]string, error) {
	if n.Secrets == nil {
		return nil, nil
	}
	s, ok := n.service(service)
	if !ok {
		return nil, nil
	}
	have, err := n.Secrets.List(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, st := range s.Package.Settings {
		if name := SecretName(service, st.Key); have[name+ending] {
			out[name] = name + ending
		}
	}
	return out, nil
}

// putBackSecrets puts the secrets kept under an ending back, keeping the
// ones they replace under now (dropping them if it's "").
func (n *Local) putBackSecrets(ctx context.Context, service, ending, now string) error {
	found, err := n.secretsEnding(ctx, service, ending)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		v, err := n.Secrets.Read(ctx, found[name])
		if err != nil {
			return err
		}
		if now == "" {
			err = n.Secrets.Replace(ctx, name, v)
		} else if err = n.keepSecretForOlder(ctx, service, name); err == nil {
			err = swapSecret(ctx, n.Secrets, name, v, name+now)
		}
		if err != nil {
			return err
		}
		if err := n.Secrets.Remove(ctx, found[name]); err != nil {
			return err
		}
	}
	return nil
}

// keySwaps are the secrets putBackSecrets would swap, for UndoKeys.
func (n *Local) keySwaps(ctx context.Context, service, ending, now string) ([]parked.Swap, error) {
	found, err := n.secretsEnding(ctx, service, ending)
	var out []parked.Swap
	for _, name := range slices.Sorted(maps.Keys(found)) {
		out = append(out, parked.Swap{Dir: name, Aside: name + now, Had: true, From: found[name]})
	}
	return out, err
}

// UndoKeys puts back the secrets of a put back that was cut short, as
// parked.SwapBack does the folders. It can be run again after being cut
// short itself, and never drops a key before it's kept somewhere else.
func UndoKeys(ctx context.Context, store SecretStore, keys []parked.Swap) error {
	have, err := store.List(ctx)
	if err != nil {
		return err
	}
	for _, k := range keys {
		if !have[k.Aside] {
			continue // not swapped yet, or back already
		}
		if !have[k.From] {
			v, err := store.Read(ctx, k.Dir)
			if err != nil {
				return err
			}
			if err := store.Replace(ctx, k.From, v); err != nil {
				return err
			}
		}
		old, err := store.Read(ctx, k.Aside)
		if err != nil {
			return err
		}
		if err := store.Replace(ctx, k.Dir, old); err != nil {
			return err
		}
		if err := store.Remove(ctx, k.Aside); err != nil {
			return err
		}
	}
	return nil
}

// removeSecretsEnding deletes a service's secrets kept under an ending.
func (n *Local) removeSecretsEnding(ctx context.Context, service, ending string) error {
	found, err := n.secretsEnding(ctx, service, ending)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Values(found)) {
		if err := n.Secrets.Remove(ctx, name); err != nil {
			return err
		}
	}
	return nil
}

// checkKeys says which of the old app's keys are brought, and what's lost
// without the others.
func checkKeys(keys []importer.Key, given []string, title string, add func(level, text, more string) *importer.Item) {
	for _, k := range keys {
		switch {
		case slices.Contains(given, k.Setting):
			add(importer.LevelOK, fmt.Sprintf("The old %s:", k.Env), title+" will use it in place of the one Roostack made.")
		case k.Password:
			add(importer.LevelInfo, fmt.Sprintf("The old %s isn't brought.", k.Env), title+" will keep the one Roostack made, which its page shows.")
		default:
			lost := k.Without
			if lost == "" {
				lost = "Anything " + title + " encrypted or signed with it can't be read with the new one Roostack made"
			}
			it := add(importer.LevelWarn, fmt.Sprintf("The old %s isn't given.", k.Env),
				strings.TrimSuffix(lost, ".")+". Give it under What goes where, if the old "+title+" had one.")
			if k.Old != "" {
				it.Code = "docker exec " + shellQuote(k.Old) + " printenv " + k.Env
			}
		}
	}
}
