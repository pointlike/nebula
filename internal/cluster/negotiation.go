package cluster

import (
	"errors"
	"fmt"

	"nebula/internal/release"
)

// A manifest-less registration is precisely the previous wire contract.
// Never infer a range (or a build identity) from an unknown legacy version.
func negotiateAgent(hello frame) (frame, error) {
	local := release.Current()
	var v int
	var err error
	if hello.Build == nil {
		if hello.Version == protocol && local.MinProtocol <= protocol && protocol <= local.MaxProtocol {
			return frame{Type: "welcome", Version: protocol}, nil
		}
		err = fmt.Errorf("unsupported legacy agent protocol %d; require v%d", hello.Version, protocol)
	} else {
		v, err = release.Negotiate(local, *hello.Build)
		if err == nil && (hello.Version < hello.Build.MinProtocol || hello.Version > hello.Build.MaxProtocol) {
			err = errors.New("registration version outside advertised protocol range")
		}
	}
	if err != nil {
		return frame{Type: "incompatible", Build: &local, Error: err.Error()}, err
	}
	return frame{Type: "welcome", Version: v, Build: &local}, nil
}

var errProtocol = errors.New("incompatible agent protocol")

// Check the selection independently before accepting an epoch or exposing
// receipts. Only an actual v5 welcome may omit the coordinator's manifest.
func checkWelcome(local release.Manifest, welcome frame) error {
	v := protocol
	if welcome.Build != nil {
		var err error
		v, err = release.Negotiate(local, *welcome.Build)
		if err != nil {
			return fmt.Errorf("%w: %v; install a compatible agent", errProtocol, err)
		}
	}
	if welcome.Type != "welcome" || welcome.Error != "" {
		// Never log arbitrary error text supplied by a peer.
		return fmt.Errorf("%w: registration rejected; check coordinator support for v%d–v%d", errProtocol, local.MinProtocol, local.MaxProtocol)
	}
	if welcome.Version != v || v < local.MinProtocol || v > local.MaxProtocol {
		return fmt.Errorf("%w: coordinator selected v%d, expected v%d", errProtocol, welcome.Version, v)
	}
	return nil
}
