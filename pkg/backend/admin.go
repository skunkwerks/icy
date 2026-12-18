package backend

import (
	"context"

	"github.com/skunkwerks/icy/pkg/config"
	"github.com/skunkwerks/icy/pkg/proto"
	"github.com/skunkwerks/icy/pkg/sshutils"
)

// IsServerAdmin reports whether the caller in ctx is a server
// administrator: their public key is one of the admin keys of the config,
// or their account has the admin flag.
//
// This is the one definition of a server admin. The ssh commands and the
// backend both use it, so that the two cannot drift apart.
func IsServerAdmin(ctx context.Context, cfg *config.Config) bool {
	if pk := sshutils.PublicKeyFromContext(ctx); pk != nil && cfg != nil {
		for _, k := range cfg.AdminKeys() {
			if sshutils.KeysEqual(pk, k) {
				return true
			}
		}
	}
	user := proto.UserFromContext(ctx)
	return user != nil && user.IsAdmin()
}
