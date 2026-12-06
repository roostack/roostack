package manager

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"roostack.cloud/roostack/internal/agent"
	"roostack.cloud/roostack/internal/instance"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/pkgspec"
	"roostack.cloud/roostack/internal/state"
	"roostack.cloud/roostack/internal/store"
)

// libMedia is a server's media part: its drives, a check that passes, and
// its libraries' sizes.
type libMedia struct {
	drives []agent.Drive
	sizes  []agent.LibraryStatus
}

func (f *libMedia) Drives(context.Context) ([]agent.Drive, error) { return f.drives, nil }
func (f *libMedia) LibraryFolders(context.Context, agent.Library) (agent.FolderList, error) {
	return agent.FolderList{}, nil
}
func (f *libMedia) Libraries(context.Context) ([]agent.LibraryStatus, error) { return f.sizes, nil }
func (f *libMedia) CheckShare(context.Context, agent.Share) (agent.FolderList, error) {
	return agent.FolderList{}, nil
}
func (f *libMedia) SaveShareLogin(context.Context, string, agent.Share) error { return nil }

// libMover records the library files it sends and takes.
type libMover struct {
	movingServer
	exported []string
	imported map[string]string
}

func (f *libMover) ExportLibrary(_ context.Context, name string, w io.Writer) error {
	f.exported = append(f.exported, name)
	_, err := io.WriteString(w, "files of "+name)
	return err
}
func (f *libMover) LibrarySize(_ context.Context, name string) (int64, error) {
	if name == "music" {
		return 48 << 30, nil
	}
	return 0, errors.New("not measured")
}
func (f *libMover) ImportLibrary(_ context.Context, folder string, r io.Reader) error {
	data, err := io.ReadAll(r)
	f.imported[folder] = string(data)
	return err
}

type libRemote struct {
	*idRemote
	mv *libMover
}

func (r *libRemote) Mover() node.Mover { return r.mv }

// The old server's libraries, and what the new one has of them: a folder
// Roostack copies (and doesn't copy twice), a drive added in one click once
// the new server sees it, a share added there already, and one no service
// reads.
func TestReplaceLibraries(t *testing.T) {
	t.Parallel()
	m, _ := newManager(t)
	ctx := context.Background()
	const oldID, newID = "n-0000000002", "n-0000000003"
	oldMv, newMv := &libMover{imported: map[string]string{}}, &libMover{imported: map[string]string{}}
	old := &libRemote{&idRemote{&fakeRemote{media: &libMedia{}},
		nodeid.Identity{ID: oldID, Name: "nuc"}, "100.96.0.2"}, oldMv}
	nw := &libRemote{&idRemote{&fakeRemote{media: &libMedia{drives: []agent.Drive{{UUID: "1111-2222", Name: "MEDIA", Kind: "usb", Usable: true}}}},
		nodeid.Identity{ID: newID, Name: "nuc-2025"}, "100.96.0.3"}, newMv}
	m.Others = func() []RemoteServer { return []RemoteServer{old, nw} }
	libs := &fakeLibraryStore{libs: []store.MediaLibrary{
		{ServerID: oldID, Name: "music", Title: "Music", Folder: "/srv/music"},
		{ServerID: oldID, Name: "films", Title: "Films", Drive: "1111-2222", DriveName: "MEDIA", Sub: "Films"},
		{ServerID: oldID, Name: "recordings", Title: "Recordings", ShareType: "smb", ShareServer: "nas", SharePath: "rec"},
		{ServerID: oldID, Name: "archive", Title: "Archive", Drive: "3333-4444"},
		{ServerID: newID, Name: "recordings", Title: "Recordings", ShareType: "smb", ShareServer: "nas", SharePath: "rec"},
	}}
	m.Libraries = libs
	services := []state.Service{
		{Package: &pkgspec.Package{Name: "navidrome", Title: "Navidrome"}, Instance: &instance.Instance{Package: "navidrome", Host: oldID, Libraries: []string{"music"}}},
		{Package: &pkgspec.Package{Name: "jellyfin", Title: "Jellyfin"}, Instance: &instance.Instance{Package: "jellyfin", Host: oldID, Libraries: []string{"films", "recordings"}}},
	}
	got := m.replaceLibraries(ctx, services, oldID, newID)
	byName := map[string]ReplaceLibrary{}
	for _, l := range got {
		byName[l.Name] = l
	}
	if l := byName["music"]; l.Kind != LibraryFolder || l.Size != 48<<30 || l.OnNew || !slices.Equal(l.Readers, []string{"navidrome"}) {
		t.Errorf("music: %+v", l)
	}
	if l := byName["films"]; l.Kind != LibraryDrive || !l.DriveSeen || l.OnNew || l.Size != -1 {
		t.Errorf("films: %+v", l)
	}
	if l := byName["recordings"]; l.Kind != LibraryShare || !l.OnNew {
		t.Errorf("recordings: %+v", l)
	}
	if l := byName["archive"]; l.DriveSeen || len(l.Readers) != 0 || got[len(got)-1].Name != "archive" {
		t.Errorf("archive (last, read by none): %+v", l)
	}

	// The folder: copied into the same folder on the new server, then
	// added there; done again, nothing more.
	if err := m.CopyLibrary(ctx, oldID, newID, "music"); err != nil {
		t.Fatal(err)
	}
	if newMv.imported["/srv/music"] != "files of music" || !m.hasLibrary(ctx, newID, "music") {
		t.Errorf("copied %v, added %v", newMv.imported, m.hasLibrary(ctx, newID, "music"))
	}
	if err := m.CopyLibrary(ctx, oldID, newID, "music"); err != nil || len(oldMv.exported) != 1 {
		t.Errorf("copied again: %v %v", err, oldMv.exported)
	}
	if err := m.CopyLibrary(ctx, oldID, newID, "films"); err == nil {
		t.Error("a library on a drive was copied")
	}

	// The drive, plugged into the new server: the same name and folder.
	if err := m.AddDriveLibrary(ctx, oldID, newID, "films"); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(libs.libs, func(l store.MediaLibrary) bool { return l.ServerID == newID && l.Name == "films" })
	if i < 0 || libs.libs[i].Drive != "1111-2222" || libs.libs[i].Title != "Films" {
		t.Errorf("films on the new server: %+v", libs.libs)
	}
	if err := m.AddDriveLibrary(ctx, oldID, newID, "music"); err == nil {
		t.Error("a folder was added as a drive")
	}
}
