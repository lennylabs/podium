package core

import (
	"github.com/lennylabs/podium/pkg/outbound"
	"github.com/lennylabs/podium/pkg/version"
)

// refuseContentPin refuses a sha256: content pin under the process's cnsa2
// profile unless content-pin has an entry.
//
// Spec: §4.7.6, §13.12 (Evaluation)
func refuseContentPin(pin version.Pin) error {
	return version.ContentPinRefusal(pin, outbound.Default().Settings())
}
