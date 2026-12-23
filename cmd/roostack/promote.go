package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/handover"
	"roostack.cloud/roostack/internal/labnet"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/nodeid"
	"roostack.cloud/roostack/internal/podman"
	"roostack.cloud/roostack/internal/store"
	"roostack.cloud/roostack/internal/usererr"
)

const promoteUsage = `Usage:
  roostack controller promote

Runs the lab from this server when its controller is gone for good (a
dead disk, a cancelled cloud server), from this server's copy of the lab
(docs/CONTROLLER-HANDOVER-PLAN.md, "Promotion"). It asks for the lab's
recovery key, which opens the copy, and an Owner's username, password,
and two-factor code. Changes made since the copy (it says how old it is)
won't be there. The lab's other servers will find this server by
themselves within about 20 minutes.

Only do this if the controller won't come back, or once it's turned off.
If it comes back, turn it off or wipe it: it may not notice that this
server has taken over, and two servers must never both run the lab.

Run it on the server taking over, as root.
`

// promoteAnswers are what the Owner types, passed from the root process,
// which has the terminal, to the roostack user's on stdin.
type promoteAnswers struct {
	RecoveryKey string `json:"recovery_key"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	Code        string `json:"code"`
}

func promoteCmd(args []string) error {
	fs := flag.NewFlagSet("controller promote", flag.ExitOnError)
	labPath := fs.String("lab", config.Default().Paths.LabFile(), "lab config file")
	fs.Usage = func() { fmt.Print(promoteUsage) }
	fs.Parse(args)
	say := func(format string, args ...any) { fmt.Printf("==> "+format+"\n", args...) }

	if os.Geteuid() == 0 {
		lab, err := config.Load(*labPath)
		if err != nil {
			return err
		}
		info, has, err := (&node.Local{Lab: lab}).ReplicaInfo(context.Background())
		if err != nil {
			return err
		}
		if !has {
			return errors.New("this server has no copy of the lab: the controller sends one once backups are set up")
		}
		say("This server's copy of the lab is from %s: changes made since won't be there", info.Made.Local().Format("Mon 2 Jan 15:04"))
		var a promoteAnswers
		in := bufio.NewReader(os.Stdin)
		if a.RecoveryKey, err = ask(in, "The lab's recovery key: ", true); err != nil {
			return err
		}
		if a.Username, err = ask(in, "An Owner's username: ", false); err != nil {
			return err
		}
		if a.Password, err = ask(in, "Their password: ", true); err != nil {
			return err
		}
		if a.Code, err = ask(in, "Their two-factor code (Enter if they have none): ", false); err != nil {
			return err
		}
		data, _ := json.Marshal(a)
		running := exec.Command("systemctl", "is-active", "--quiet", "roostack").Run() == nil
		if running {
			say("Stopping Roostack here while this server takes over (services keep running)")
			if out, err := exec.Command("systemctl", "stop", "roostack").CombinedOutput(); err != nil {
				return fmt.Errorf("stopping roostack: %w: %s", err, out)
			}
		}
		err = runAsRoostackWith([]string{"controller", "promote", "-lab", *labPath}, strings.NewReader(string(data)))
		if running || err == nil {
			say("Starting Roostack here")
			if out, serr := exec.Command("systemctl", "start", "roostack").CombinedOutput(); serr != nil {
				return errors.Join(err, fmt.Errorf("starting roostack: %w: %s", serr, out))
			}
		}
		return err
	}
	var a promoteAnswers
	if err := json.NewDecoder(os.Stdin).Decode(&a); err != nil {
		return errors.New("run this as root, which asks for the recovery key")
	}
	return promote(context.Background(), *labPath, a, say)
}

// ask reads an answer from the terminal, not shown as it's typed when
// secret.
func ask(in *bufio.Reader, prompt string, secret bool) (string, error) {
	fmt.Print(prompt)
	if secret {
		if err := stty("-echo"); err == nil {
			defer func() { stty("echo"); fmt.Println() }()
		}
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}

func stty(arg string) error {
	cmd := exec.Command("stty", arg)
	cmd.Stdin = os.Stdin
	return cmd.Run()
}

// promote makes this server the lab's controller from its replica, with
// Roostack stopped here, from the command line.
func promote(ctx context.Context, labPath string, a promoteAnswers, say func(string, ...any)) error {
	lab, err := config.Load(labPath)
	if err != nil {
		return err
	}
	st, err := store.Open(lab.Paths.DatabaseFile())
	if err != nil {
		return err
	}
	defer st.Close()
	return promoteWith(ctx, lab, labPath, st, a, say)
}

// errWrongOwner refuses a promotion whose recovery key was right, but whose
// sign-in isn't an Owner's.
var errWrongOwner = usererr.New("That isn't an Owner's username, password, and code in this lab.")

// promoteWith makes this server the lab's controller from its replica
// (handover.StageReplica, CheckOwner, PreparePromotion, Install,
// labnet.Promote), with its database st; the caller restarts Roostack.
func promoteWith(ctx context.Context, lab config.Lab, labPath string, st *store.Store, a promoteAnswers, say func(string, ...any)) error {
	stateDir := lab.Paths.StateDir
	m, inLab, err := labnet.LoadMembership(stateDir)
	if err != nil {
		return err
	}
	if !inLab || m.Role != config.RoleNode {
		return usererr.New("This server runs the lab already, or isn't in one.")
	}
	self, err := nodeid.LoadOrCreate(stateDir)
	if err != nil {
		return err
	}
	file, _ := node.ReplicaFiles(stateDir)
	info, has, err := (&node.Local{Lab: lab}).ReplicaInfo(ctx)
	if err != nil || !has {
		return errors.Join(usererr.New("This server has no copy of the lab."), err)
	}
	sealed, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	staged, err := os.MkdirTemp(stateDir, "promote-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staged)
	dir := filepath.Join(staged, "lab")
	say("Opening this server's copy of the lab")
	old, err := handover.StageReplica(sealed, a.RecoveryKey, dir)
	if errors.Is(err, handover.ErrReplicaKey) {
		return usererr.New("That isn't this lab's recovery key (or this server's copy of the lab is damaged).")
	}
	if err != nil {
		return err
	}
	if err := handover.CheckOwner(ctx, dir, a.Username, a.Password, a.Code, time.Now()); errors.Is(err, handover.ErrNotOwner) {
		return errWrongOwner
	} else if err != nil {
		return err
	}
	say("Taking over from %s, as it was at %s", old.Name, info.Made.Local().Format("Mon 2 Jan 15:04"))
	note := handover.Note{From: old.Name, To: self.Name, At: time.Now(), Promoted: info.Made, Old: old.ID}
	moved, err := handover.PreparePromotion(ctx, dir, self.ID, old, note)
	if err != nil {
		return err
	}
	if err := handover.Install(ctx, dir, lab.Paths, labPath, st, podman.NewSecrets()); err != nil {
		return fmt.Errorf("putting the lab's state in place: %w", err)
	}
	// Its own backups at the old controller's store (named by the address
	// this server takes) follow it, as the lab's records did.
	if err := labnet.FollowStore(stateDir, moved, netip.Addr{}); err != nil {
		return err
	}
	staged2, err := config.Load(labPath)
	if err != nil {
		return err
	}
	epoch := max(m.Epoch, info.Epoch) + 1
	if err := labnet.Promote(stateDir, self.ID, staged2.Name, epoch); err != nil {
		return err
	}
	say("%s runs the lab now (epoch %d). The other servers will find it by themselves within about 20 minutes", self.Name, epoch)
	return nil
}
