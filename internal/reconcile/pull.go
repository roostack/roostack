package reconcile

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// pullBeforeRestart notes the image a changed Quadlet file moves its unit
// to, when it's one from a registry.
func (p *Plan) pullBeforeRestart(name, old, content string) {
	image := quadletImage(content)
	if image == "" || image == quadletImage(old) || strings.HasSuffix(image, ".image") {
		return
	}
	if p.RestartPulls == nil {
		p.RestartPulls = map[string]string{}
	}
	p.RestartPulls[UnitFor(name)] = image
}

// pullChanged downloads the images changed units will move to while they're
// still running, since a restart that has to download one leaves the unit
// down for as long as that takes, or for good if it fails. A unit whose
// image can't be downloaded is taken out of the plan, keeping its old file,
// and returned with why.
func (r *Reconciler) pullChanged(ctx context.Context, p *Plan) (held []UnitError) {
	if r.Pull == nil {
		return nil
	}
	for _, unit := range slices.Sorted(maps.Keys(p.RestartPulls)) {
		image := p.RestartPulls[unit]
		r.Log.Step("Downloading %s's new image", strings.TrimSuffix(unit, ".service"))
		r.Log.Printf("%s", image)
		err := r.Pull(ctx, image, r.Log)
		if err == nil {
			continue
		}
		p.Write = slices.DeleteFunc(p.Write, func(f FileChange) bool { return UnitFor(filepath.Base(f.Path)) == unit })
		p.RestartUnits = slices.DeleteFunc(p.RestartUnits, func(u string) bool { return u == unit })
		held = append(held, UnitError{Unit: unit, Err: fmt.Errorf("downloading %s, so %s was left on its old image: %w", image, unit, err)})
	}
	return held
}
