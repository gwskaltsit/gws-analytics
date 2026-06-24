// CLI for a one-time generation of master secrets (KEK + per-install salt).
//
// Usage:
//
//	go run ./cmd/generate-master-secrets
//
// Output: 128 hex chars (64B). Store it somewhere safe.
//
// Deployment:
//
//	# Option 1 — env (for containers)
//	export GWS_MASTER_SECRETS=<hex>
//
//	# Option 2 — a file with mode 0400 (for systemd LoadCredential)
//	echo '<hex>' > /etc/gws-prod/master.secrets
//	chmod 0400 /etc/gws-prod/master.secrets
//	# in systemd:
//	#   LoadCredential=master.secrets:/etc/gws-prod/master.secrets
//	#   Environment=GWS_MASTER_SECRETS_FILE=%d/master.secrets
//
// WARNING: if you lose the secrets, ALL encrypted data becomes unrecoverable.
// Changing the secrets locks every user out of their store. Rotation is a separate process.
package main

import (
	"fmt"
	"os"

	"gws-prod/internal/crypto"
)

func main() {
	secrets, err := crypto.GenerateMasterSecrets()
	if err != nil {
		fmt.Fprintln(os.Stderr, "generate failed:", err)
		os.Exit(1)
	}
	defer secrets.Wipe()

	fmt.Println(secrets.Hex())
	fmt.Fprintln(os.Stderr, "")
	fmt.Fprintln(os.Stderr, "✔  Master secrets generated (printed to stdout).")
	fmt.Fprintln(os.Stderr, "   Store this value in a secure vault.")
	fmt.Fprintln(os.Stderr, "   Set GWS_MASTER_SECRETS=<hex> or GWS_MASTER_SECRETS_FILE=<path>.")
}
