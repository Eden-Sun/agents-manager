package remotecargo

import (
	"bufio"
	"errors"
	"io"
	"strconv"
	"strings"
)

type remoteDir struct {
	Path     string
	Locked   bool
	Busy     bool
	IdleSecs uint64
}

type handshake struct {
	Root      string
	Dir       string
	Token     string
	Dirs      []remoteDir
	DiskFree  uint64
	DiskTotal uint64
	HasDisk   bool
	Slot      int
	SlotMax   int
	HasSlot   bool
}

type waitObs struct {
	Outcome       string
	SharedWaitSec *uint64
	SlotWaitSec   *uint64
}

type busyError struct {
	Waiters int
}

func (e busyError) Error() string { return "remote Cargo shared target is busy" }

func readHandshake(r *bufio.Reader) (handshake, waitObs, error) {
	var hs handshake
	var obs waitObs
	for {
		line, err := r.ReadString('\n')
		if errors.Is(err, io.EOF) && line == "" {
			return handshake{}, obs, errors.New("remote workdir guard exited before handing out a directory")
		}
		if err != nil && !errors.Is(err, io.EOF) {
			return handshake{}, obs, err
		}
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		switch {
		case len(f) == 1 && f[0] == "END" && hs.Dir != "":
			return hs, obs, nil
		case len(f) == 2 && f[0] == "ROOT":
			hs.Root = f[1]
		case len(f) == 3 && f[0] == "DIR":
			hs.Dir, hs.Token = f[1], f[2]
		case len(f) == 5 && f[0] == "D":
			idle, perr := strconv.ParseInt(f[4], 10, 64)
			if perr != nil || idle < 0 {
				idle = 0
			}
			hs.Dirs = append(hs.Dirs, remoteDir{Path: f[1], Locked: f[2] == "1", Busy: f[3] == "1", IdleSecs: uint64(idle)})
		case len(f) == 3 && f[0] == "F":
			free, e1 := strconv.ParseUint(f[1], 10, 64)
			total, e2 := strconv.ParseUint(f[2], 10, 64)
			hs.HasDisk = e1 == nil && e2 == nil
			hs.DiskFree, hs.DiskTotal = free, total
		case len(f) == 3 && f[0] == "SLOT":
			i, e1 := strconv.Atoi(f[1])
			m, e2 := strconv.Atoi(f[2])
			hs.HasSlot = e1 == nil && e2 == nil
			hs.Slot, hs.SlotMax = i, m
		case len(f) == 4 && f[0] == "OUTCOME":
			obs.Outcome = f[1]
			obs.SharedWaitSec = parseU64Ptr(f[2])
			obs.SlotWaitSec = parseU64Ptr(f[3])
		case len(f) == 2 && f[0] == "BUSY":
			n, _ := strconv.Atoi(f[1])
			return handshake{}, obs, busyError{Waiters: n}
		}
		if err != nil {
			return handshake{}, obs, errors.New("remote workdir guard exited before handing out a directory")
		}
	}
}

func parseU64Ptr(s string) *uint64 {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil {
		return nil
	}
	return &v
}
