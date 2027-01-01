package winbg

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runKey        = `Software\Microsoft\Windows\CurrentVersion\Run`
	maxRunCommand = 260
)

func ReadAutostart(want string) (Autostart, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return Autostart{State: AutostartOff}, nil
	}
	if err != nil {
		return Autostart{}, err
	}
	defer k.Close()
	value, _, err := k.GetStringValue(ValueName)
	if err != nil && !errors.Is(err, registry.ErrNotExist) {
		return Autostart{}, err
	}
	return judge(value, err == nil, want, func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	}), nil
}

func SetAutostart(enabled bool, command string) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enabled {
		if err := k.DeleteValue(ValueName); err != nil && !errors.Is(err, registry.ErrNotExist) {
			return err
		}
		return nil
	}
	encoded, err := windows.UTF16FromString(command)
	if err != nil {
		return err
	}
	if len(encoded)-1 > maxRunCommand {
		return fmt.Errorf("%w: %d characters, Windows runs at most %d", ErrCommandTooLong, len(encoded)-1, maxRunCommand)
	}
	return k.SetStringValue(ValueName, command)
}
