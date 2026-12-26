//go:build !linux

package voicecall

import "context"

func (a *ALSA) Ready() bool { return false }

func (a *ALSA) Open(context.Context, Owner, int) (Device, error) { return nil, ErrAudioMissing }
