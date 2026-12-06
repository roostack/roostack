package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const lsblkFixture = `{"blockdevices": [
 {"name":"sr0","path":"/dev/sr0","type":"rom","size":1073741312,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"sata","rm":true,"hotplug":false,"model":"QEMU DVD-ROM","fsavail":null},
 {"name":"vda","path":"/dev/vda","type":"disk","size":42949672960,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"virtio","rm":false,"hotplug":false,"model":null,"fsavail":null,
  "children":[
   {"name":"vda1","path":"/dev/vda1","type":"part","size":42815438336,"fstype":"ext4","label":null,"uuid":"4d07a1b2-0000-4000-8000-000000000001","mountpoints":["/"],"tran":"virtio","rm":false,"hotplug":false,"model":null,"fsavail":36482535424},
   {"name":"vda15","path":"/dev/vda15","type":"part","size":130023424,"fstype":"vfat","label":null,"uuid":"B1C2","mountpoints":["/boot/efi"],"tran":"virtio","rm":false,"hotplug":false,"model":null,"fsavail":120000000}]},
 {"name":"sdb","path":"/dev/sdb","type":"disk","size":128043712512,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":"SanDisk Ultra","fsavail":null,
  "children":[
   {"name":"sdb1","path":"/dev/sdb1","type":"part","size":128042663936,"fstype":"exfat","label":"BACKUP","uuid":"64B1-2F3C","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null}]},
 {"name":"nvme1n1","path":"/dev/nvme1n1","type":"disk","size":1000204886016,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"nvme","rm":false,"hotplug":false,"model":"Samsung SSD 980","fsavail":null},
 {"name":"sdc","path":"/dev/sdc","type":"disk","size":2000398934016,"fstype":"LVM2_member","label":null,"uuid":"lvm","mountpoints":[],"tran":"sata","rm":false,"hotplug":false,"model":"WD Red","fsavail":null},
 {"name":"sde","path":"/dev/sde","type":"disk","size":64000000000,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":"Evil\u000aStick","fsavail":null,
  "children":[
   {"name":"sde1","path":"/dev/sde1","type":"part","size":64000000000,"fstype":"ext4","label":"x\u000aUUID=0 / ext4","uuid":"3e2f6a1c-0000-4000-8000-000000000003","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null},
   {"name":"sde2","path":"/dev/sde2","type":"part","size":1000,"fstype":"ext4","label":null,"uuid":"0 / ext4 defaults\u000aUUID=1","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null}]},
 {"name":"sdf","path":"/dev/sdf","type":"disk","size":32000000000,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":"Mac drive","fsavail":null,
  "children":[
   {"name":"sdf1","path":"/dev/sdf1","type":"part","size":32000000000,"fstype":"hfsplus","label":null,"uuid":"5f6e7d8c-0000-4000-8000-000000000004","partuuid":"11111111-02","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null}]},
 {"name":"sdg","path":"/dev/sdg","type":"disk","size":32000000000,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":"Old Mac drive","fsavail":null,
  "children":[
   {"name":"sdg1","path":"/dev/sdg1","type":"part","size":32000000000,"fstype":"hfsplus","label":null,"uuid":"6a7b8c9d-0000-4000-8000-000000000005","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null}]},
 {"name":"sdh","path":"/dev/sdh","type":"disk","size":32000000000,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":"Odd drive","fsavail":null,
  "children":[
   {"name":"sdh1","path":"/dev/sdh1","type":"part","size":32000000000,"fstype":"ext4","label":null,"uuid":"not-a-uuid","mountpoints":[],"tran":"usb","rm":true,"hotplug":true,"model":null,"fsavail":null}]},
 {"name":"sdd","path":"/dev/sdd","type":"disk","size":500107862016,"fstype":null,"label":null,"uuid":null,"mountpoints":[],"tran":"sata","rm":false,"hotplug":false,"model":"Old disk","fsavail":null,
  "children":[
   {"name":"sdd1","path":"/dev/sdd1","type":"part","size":500106813440,"fstype":"ext4","label":"photos","uuid":"aa11a1b2-0000-4000-8000-000000000002","mountpoints":["/data"],"tran":"sata","rm":false,"hotplug":false,"model":null,"fsavail":400000000000}]}
]}`

// sdf's filesystem is in fstab (by PARTUUID), so it's in use.
const fstabFixture = "PARTUUID=d578426d-01 / ext4 rw 0 1\n# comment\nPARTUUID=11111111-02 /mnt/mac hfsplus ro,nofail 0 2\n"

func TestParseDrives(t *testing.T) {
	drives, err := parseDrives([]byte(lsblkFixture), 30<<30, fstabFixture, func(p string) string { return p })
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]Drive{}
	for _, d := range drives {
		byID[d.ID] = d
	}
	if len(drives) != 8 {
		t.Fatalf("drives = %+v", drives)
	}
	if s := byID["system"]; s.Kind != "system" || !s.Usable || s.Erasable || s.Free != 30<<30 || s.Size != 42949672960 {
		t.Errorf("system = %+v", s)
	}
	// A drive with a filesystem backups can use is never erased (M18).
	if u := byID["uuid:64B1-2F3C"]; u.Kind != "usb" || u.Name != "BACKUP" || u.FSType != "exfat" || !u.Usable || u.Erasable ||
		u.Disk != "/dev/sdb" || u.Mount != "" || u.Free != -1 {
		t.Errorf("usb = %+v", u)
	}
	if n := byID["disk:/dev/nvme1n1"]; n.Kind != "disk" || n.Usable || !n.Erasable || n.Name != "Samsung SSD 980" || n.Confirm != "" {
		t.Errorf("blank disk = %+v", n)
	}
	if d := byID["uuid:aa11a1b2-0000-4000-8000-000000000002"]; d.Mount != "/data" || d.Free != 400000000000 || d.Name != "photos" || d.Erasable {
		t.Errorf("mounted disk = %+v", d)
	}
	// A crafted label and model lose their newlines; a filesystem with a
	// UUID that isn't one isn't offered (M17).
	if e := byID["uuid:3e2f6a1c-0000-4000-8000-000000000003"]; e.Name != "xUUID=0 / ext4" || e.Model != "EvilStick" || e.Erasable {
		t.Errorf("crafted label = %+v", e)
	}
	for _, d := range drives {
		if d.Device == "/dev/sde2" || d.Device == "/dev/sdh1" {
			t.Errorf("a filesystem with an odd UUID is offered: %+v", d)
		}
	}
	if h := byID["disk:/dev/sdh"]; h.Usable || h.Erasable {
		t.Errorf("a disk with an ext4 filesystem (odd UUID) isn't erased: %+v", h)
	}
	// Something backups can't use: erasable unless fstab has it.
	if f := byID["disk:/dev/sdf"]; f.Erasable {
		t.Errorf("a disk in fstab = %+v", f)
	}
	if g := byID["disk:/dev/sdg"]; !g.Erasable || g.Confirm != ConfirmReplug {
		t.Errorf("an unused Mac drive = %+v", g)
	}
	if _, ok := byID["uuid:lvm"]; ok {
		t.Error("an LVM disk isn't offered")
	}
}

func TestNetworkDrives(t *testing.T) {
	mounts := "/dev/vda1 / ext4 rw 0 0\n//nas.local/backups /mnt/nas cifs rw,relatime 0 0\nnas:/export /mnt/nfs\\040share nfs4 rw 0 0\n"
	got := networkDrives(mounts, func(string) (int64, int64) { return 5, 10 })
	if len(got) != 2 || got[0].ID != "mount:/mnt/nas" || got[0].Name != "//nas.local/backups" || got[1].Mount != "/mnt/nfs share" ||
		got[0].Kind != "network" || got[0].Free != 5 {
		t.Errorf("network = %+v", got)
	}
}

func TestInFstab(t *testing.T) {
	dev := []lsblkDevice{{Path: "/dev/sdb1", UUID: ptr("64B1-2F3C"), Label: ptr("BACKUP")}}
	resolve := func(p string) string {
		if p == "/dev/disk/by-id/usb-1" {
			return "/dev/sdb1"
		}
		return p
	}
	for tab, want := range map[string]bool{
		"UUID=64b1-2f3c /mnt/x exfat defaults 0 2":   true,
		`LABEL="BACKUP" /mnt/x exfat defaults 0 2`:   true,
		"/dev/sdb1 /mnt/x exfat defaults 0 2":        true,
		"/dev/disk/by-id/usb-1 /mnt/x exfat 0 2":     true,
		"# UUID=64B1-2F3C /mnt/x exfat defaults 0 2": false,
		"UUID=64B1-2F3D /mnt/x exfat defaults 0 2":   false,
		"LABEL= /mnt/x exfat defaults 0 2":           false,
	} {
		if got := inFstab(dev, tab, resolve); got != want {
			t.Errorf("%q: %v, want %v", tab, got, want)
		}
	}
}

func ptr(s string) *string { return &s }

func TestFstabLine(t *testing.T) {
	usb := Drive{UUID: "64B1-2F3C", FSType: "exfat"}
	if got, _ := fstabLine(usb, "/mnt/roostack-backup", 999, 989); got !=
		"UUID=64B1-2F3C /mnt/roostack-backup exfat nosuid,nodev,noexec,nofail,x-systemd.automount,x-systemd.device-timeout=10s,uid=999,gid=989,umask=077 0 2" {
		t.Errorf("exfat: %s", got)
	}
	if got, _ := fstabLine(Drive{UUID: "64B1-2F3C", FSType: "ext4"}, "/mnt/x", 1, 1); strings.Contains(got, "uid=") || !strings.Contains(got, " nosuid,nodev,noexec,nofail,") {
		t.Errorf("ext4: %s", got)
	}
	if got, _ := fstabLine(Drive{UUID: "0123456789ABCDEF", FSType: "ntfs"}, "/mnt/x", 1, 1); !strings.Contains(got, " ntfs3 ") {
		t.Errorf("ntfs uses the kernel's driver: %s", got)
	}
	// Nothing that could split the line or add one (M17).
	for _, bad := range []Drive{{UUID: "a b", FSType: "ext4"}, {UUID: "a\nUUID=b", FSType: "ext4"}, {UUID: "", FSType: "ext4"},
		{UUID: "a#b", FSType: "ext4"}} {
		if line, err := fstabLine(bad, "/mnt/x", 1, 1); err == nil {
			t.Errorf("%q: %q, want an error", bad.UUID, line)
		}
	}
	if _, err := fstabLine(Drive{UUID: "64B1-2F3C", FSType: "ext4"}, "/mnt/a b", 1, 1); err == nil {
		t.Error("a mount point with a space")
	}
}

func TestValidUUID(t *testing.T) {
	for s, want := range map[string]bool{
		"120695a4-65b6-43c4-b138-ec5c87087ad8": true, "64B1-2F3C": true, "0123456789ABCDEF": true,
		"": false, "4d07": false, "64B1-2F3C\n": false, "../../etc": false, "120695a4-65b6-43c4-b138-ec5c87087ad8 x": false,
	} {
		if ValidUUID(s) != want {
			t.Errorf("%q: want %v", s, want)
		}
	}
}

func TestPrepareFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the roostack folder is made with Linux's mkdirat and openat")
	}
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	// Only the roostack folder is made: the folder given must exist.
	if _, err := prepareFolder(filepath.Join(root, "backup"), []string{root}, uid, gid); err == nil {
		t.Error("a folder that doesn't exist")
	}
	if _, err := os.Lstat(filepath.Join(root, "backup")); err == nil {
		t.Error("a missing folder was made")
	}
	os.Mkdir(filepath.Join(root, "backup"), 0o755)
	got, err := prepareFolder(filepath.Join(root, "backup"), []string{root}, uid, gid)
	if err != nil || got != filepath.Join(root, "backup", "roostack") {
		t.Fatalf("prepare: %q %v", got, err)
	}
	if fi, err := os.Stat(got); err != nil || fi.Sys().(*syscall.Stat_t).Uid != uint32(uid) || fi.Mode().Perm() != 0o750 {
		t.Errorf("the roostack folder: %v %v", fi, err)
	}
	if again, err := prepareFolder(filepath.Join(root, "backup"), []string{root}, uid, gid); err != nil || again != got {
		t.Errorf("again: %q %v", again, err)
	}
	for _, bad := range []string{"relative", "/etc", filepath.Join(root, "..", "escape")} {
		if _, err := prepareFolder(bad, []string{root}, uid, gid); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	// A symlink can't lead elsewhere.
	outside := t.TempDir()
	os.Symlink(outside, filepath.Join(root, "link"))
	if _, err := prepareFolder(filepath.Join(root, "link"), []string{root}, uid, gid); err == nil {
		t.Error("a symlink out of the allowed places")
	}
	// Nor a folder beneath one: nothing may be made out there before the
	// request is refused (the roostack user can plant symlinks in
	// /srv/roostack, and a folder it owns in /etc would give it root).
	if _, err := prepareFolder(filepath.Join(root, "link", "made"), []string{root}, uid, gid); err == nil {
		t.Error("a folder beneath a symlink out of the allowed places")
	}
	if _, err := os.Lstat(filepath.Join(outside, "made")); err == nil {
		t.Error("a folder was made outside the allowed places")
	}
	// A symlink that stays inside is fine.
	os.Mkdir(filepath.Join(root, "real"), 0o755)
	os.Symlink(filepath.Join(root, "real"), filepath.Join(root, "inside"))
	if got, err := prepareFolder(filepath.Join(root, "inside"), []string{root}, uid, gid); err != nil ||
		got != filepath.Join(root, "real", "roostack") {
		t.Errorf("a symlink inside: %q %v", got, err)
	}
	// Someone else's folder with things in it isn't taken over.
	other := filepath.Join(root, "other", "roostack")
	os.MkdirAll(other, 0o755)
	os.WriteFile(filepath.Join(other, "theirs"), nil, 0o644)
	if _, err := prepareFolder(filepath.Join(root, "other"), []string{root}, uid+1, gid); err == nil {
		t.Error("someone else's folder")
	}
}

// The roostack folder is never a symlink followed, even one the roostack
// user put there to point at another folder.
func TestPrepareFolderRefusesSymlink(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the roostack folder is made with Linux's mkdirat and openat")
	}
	root, outside := t.TempDir(), t.TempDir()
	os.Mkdir(filepath.Join(root, "backup"), 0o755)
	for _, target := range []string{outside, filepath.Join(root, "backup", "elsewhere")} {
		os.Remove(filepath.Join(root, "backup", "roostack"))
		if err := os.Symlink(target, filepath.Join(root, "backup", "roostack")); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareFolder(filepath.Join(root, "backup"), []string{root}, os.Getuid(), os.Getgid()); err == nil {
			t.Errorf("a roostack folder that's a symlink to %s", target)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "backup", "elsewhere")); err == nil {
		t.Error("the symlink's target was made")
	}
}

func TestPartitionIn(t *testing.T) {
	// As lsblk prints one disk (flat, even without --list).
	out := `{"blockdevices": [{"path": "/dev/sdb", "type": "disk"},{"path": "/dev/sdb1", "type": "part"}]}`
	if got := partitionIn([]byte(out)); got != "/dev/sdb1" {
		t.Errorf("partition = %q", got)
	}
	if got := partitionIn([]byte(`{"blockdevices": [{"path": "/dev/sdb", "type": "disk"}]}`)); got != "" {
		t.Errorf("no partition yet: %q", got)
	}
}

func TestFstabMount(t *testing.T) {
	fstab := "PARTUUID=1efb / ext4 rw 0 1\n# Added by Roostack: a backup drive (TEST)\nUUID=1725 /mnt/roostack-test ext4 defaults,nofail 0 2\n"
	if got := fstabMount(fstab, "1725"); got != "/mnt/roostack-test" {
		t.Errorf("known: %q", got)
	}
	if got := fstabMount(fstab, "17"); got != "" {
		t.Errorf("unknown: %q", got)
	}
}

func TestUpdateFstab(t *testing.T) {
	fstab := "UUID=1725 /data ext4 defaults 0 2\n# Added by Roostack: a backup drive (TEST)\nUUID=1725 /mnt/roostack-test ext4 old 0 2\n"
	got := updateFstab(fstab, "1725", "UUID=1725 /mnt/roostack-test ext4 new 0 2")
	if !strings.Contains(got, "ext4 new") || !strings.Contains(got, "/data ext4 defaults") {
		t.Errorf("only Roostack's own line changes:\n%s", got)
	}
}

// A disk with nothing backups can use isn't always empty: what's on it is
// named for whoever erases it, and a member of anyone's RAID, a cache, or a
// cluster's disk is never offered.
func TestDrivesHolds(t *testing.T) {
	disk := func(fs string) []Drive {
		js := fmt.Sprintf(`{"blockdevices":[{"name":"sdb","path":"/dev/sdb","type":"disk","size":1000,"fstype":null,
			"children":[{"name":"sdb1","path":"/dev/sdb1","type":"part","size":900,"fstype":%s,"mountpoints":[null]}]}]}`, fs)
		d, err := parseDrives([]byte(js), 0, "", func(s string) string { return s })
		if err != nil {
			t.Fatal(err)
		}
		return d[1:]
	}
	if d := disk("null"); len(d) != 1 || !d[0].Erasable || d[0].Holds != nil || d[0].HoldsText() != "" {
		t.Errorf("an empty disk: %+v", d)
	}
	for fs, want := range map[string]string{"hfsplus": "a Mac filesystem (hfsplus)", "BitLocker": "a Windows drive encrypted with BitLocker (BitLocker)",
		"bcachefs": "a filesystem Roostack can't use (bcachefs)", "a\"b\nc": "a filesystem Roostack can't use (abc)"} {
		q, _ := json.Marshal(fs)
		if d := disk(string(q)); len(d) != 1 || !d[0].Erasable || d[0].HoldsText() != want {
			t.Errorf("%s: %+v %q", fs, d, d[0].HoldsText())
		}
	}
	for _, fs := range []string{"isw_raid_member", "ddf_raid_member", "bcache", "ceph_bluestore", "VMFS_volume_member", "LVM2_member"} {
		if d := disk(`"` + fs + `"`); len(d) != 0 {
			t.Errorf("%s was offered: %+v", fs, d)
		}
	}
	// Something on a disk other than a USB drive takes root to erase; a
	// partition table alone is something.
	if d := disk(`"hfsplus"`); d[0].Kind != "disk" || d[0].Confirm != ConfirmRoot {
		t.Errorf("an internal Mac disk: %+v", d[0])
	}
	d, _ := parseDrives([]byte(`{"blockdevices":[{"name":"sdb","path":"/dev/sdb","type":"disk","size":1000,"pttype":"gpt","tran":"usb"}]}`),
		0, "", func(s string) string { return s })
	if d[1].Confirm != ConfirmReplug || d[1].HoldsText() != "a partition table (gpt)" {
		t.Errorf("a partition table: %+v", d[1])
	}
	two := Drive{Holds: []string{"hfsplus", "apfs", "udf"}}
	if got := two.HoldsText(); got != "a Mac filesystem (hfsplus), a Mac filesystem (apfs), and a CD or DVD image (udf)" {
		t.Errorf("several: %q", got)
	}
}

// A folder to copy a library into is made fresh, readable by everyone, and
// never one that's there already unless the roostack user owns it.
func TestPrepareLibraryFolder(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the folder is made with Linux's mkdirat and openat")
	}
	root := t.TempDir()
	uid, gid := os.Getuid(), os.Getgid()
	got, err := prepareIn(root, "music", []string{root}, uid, gid, 0o755, true)
	if err != nil || got != filepath.Join(root, "music") {
		t.Fatalf("prepare: %q %v", got, err)
	}
	if fi, err := os.Stat(got); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("the folder: %v %v", fi, err)
	}
	// From an earlier try, with files in it: still the roostack user's.
	os.WriteFile(filepath.Join(got, "song.flac"), nil, 0o644)
	if again, err := prepareIn(root, "music", []string{root}, uid, gid, 0o755, true); err != nil || again != got {
		t.Errorf("again: %q %v", again, err)
	}
	// Someone else's, even empty, isn't taken over.
	os.Mkdir(filepath.Join(root, "films"), 0o755)
	if _, err := prepareIn(root, "films", []string{root}, uid+1, gid, 0o755, true); err == nil {
		t.Error("someone else's empty folder was taken over")
	}
	// Only under the allowed places, and not one of Roostack's own.
	h := LinuxHost{UID: uid, GID: gid}
	for _, bad := range []string{"/etc/x", "relative", "/srv", "/srv/roostack", "/srv/roostack/x", "/mnt/.."} {
		if _, err := h.PrepareLibraryFolder(bad); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
}
