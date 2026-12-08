package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/cheetahrunout/cr-agent/internal/pairing"
	"github.com/cheetahrunout/cr-agent/internal/store"
)

// ConnectStored starts the link with the stored pairing. It reports false when this PC is not paired.
func (a *Agent) ConnectStored() bool {
	st := a.cfg.Store
	if st == nil {
		return false
	}
	key, err := st.MachineKey()
	hub := st.Config().Hub
	if err != nil || hub == "" {
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			a.log.Error("the stored machine key cannot be read; pair again", "err", err.Error())
		}
		return false
	}
	// config.json is a plain file anyone running as the user can edit: the hub it names goes through
	// the build's host allowlist on every start, or a changed file could send the key elsewhere (B11).
	checked, err := a.cfg.CheckHub(hub)
	if err != nil {
		a.log.Error("the stored hub is not one this build accepts; pair again", "err", err.Error())
		return false
	}
	a.Connect(checked, key)
	return true
}

// PairWith runs the pairing exchange (ruling B1) against an already validated hub URL and code,
// stores the new machine key, and connects with it. A PC that was paired before sends its machine id,
// so the hub can offer "Replace key"; waiting is called while the host makes that choice in the hub.
func (a *Agent) PairWith(ctx context.Context, hub, code string, pc *pairing.Client, waiting func()) (*pairing.Result, error) {
	st := a.cfg.Store
	if st == nil {
		return nil, errors.New("pairing needs a store")
	}
	if pc == nil {
		pc = &pairing.Client{}
	}
	res, err := pc.Pair(ctx, hub, code, st.Config().MachineID, waiting)
	if err != nil {
		return nil, err
	}
	if err := st.SavePairing(res.Hub, res.MachineID, res.Slug, res.KeyID, res.Key); err != nil {
		a.log.Error("pairing not saved", "err", err.Error())
		return nil, &pairing.Error{Problem: pairing.ProblemStore}
	}
	a.log.Info("paired", "machine_id", res.MachineID, "slug", res.Slug, "key_id", res.KeyID) // never the key
	a.Connect(res.Hub, res.Key)
	return res, nil
}

// Unpair stops the link and forgets the machine key.
func (a *Agent) Unpair() error {
	a.Disconnect()
	a.linkMu.Lock()
	a.linkHub, a.linkKey, a.phase = "", "", ""
	a.linkMu.Unlock()
	if a.cfg.Store == nil {
		return nil
	}
	err := a.cfg.Store.Unpair()
	a.cfg.OnChange()
	return err
}

// pendingPair is a pairing by code that was started and not finished: the key minted for it, saved before the hub was asked.
type pendingPair struct {
	Hub      string      `json:"hub"`
	CodeHash string      `json:"code_sha256"`
	Key      pairing.Key `json:"key"`
}

func codeHash(code string) string {
	h := sha256.Sum256([]byte(code))
	return hex.EncodeToString(h[:])
}

// ErrPairCodeIgnored says CR_PAIR_CODE was not used: this agent already holds a machine key, or the hub refused that code
// before. Neither is a failure: the agent goes on as it is.
var ErrPairCodeIgnored = errors.New("the pairing code was not used")

// PairByCode pairs with a code the host set at deploy (CR_PAIR_CODE, ruling B86), used once. With a machine key already in
// the state folder, or a code the hub refused before, it does nothing and says ErrPairCodeIgnored. The key is minted and
// saved as pending before the hub is asked, so a restart in the middle presents the same key again rather than spending the
// code on a new one. A refusal by the hub is remembered, so a restart does not spend another attempt on the same code; the
// agent stays up and unpaired. hub and code are already checked (pairing.ParseInput). The hub's pairing is unchanged.
func (a *Agent) PairByCode(ctx context.Context, hub, code string, pc *pairing.Client, waiting func()) (*pairing.Result, error) {
	st := a.cfg.Store
	if st == nil {
		return nil, errors.New("pairing needs a store")
	}
	if st.Paired() {
		return nil, ErrPairCodeIgnored
	}
	hash := codeHash(code)
	if st.Config().PairCodeRefused == hash {
		return nil, ErrPairCodeIgnored
	}
	if pc == nil {
		pc = &pairing.Client{}
	}
	save := func(k pairing.Key) error {
		b, _ := json.Marshal(pendingPair{Hub: hub, CodeHash: hash, Key: k})
		return st.WriteSecret(store.SecretPendingPair, b)
	}
	key := pairing.NewKey()
	var p pendingPair
	if b, err := st.ReadSecret(store.SecretPendingPair); err == nil && json.Unmarshal(b, &p) == nil && p.Hub == hub && p.CodeHash == hash && p.Key.Valid() {
		key = p.Key
		a.log.Info("resuming the pairing started before a restart, with the key minted for it", "key_id", key.ID)
	} else if err := save(key); err != nil {
		// Without the key on disk first, a restart could not resume: the code is not spent until it is.
		a.log.Error("the pairing key could not be saved; the code is not used", "err", err.Error())
		return nil, &pairing.Error{Problem: pairing.ProblemStore}
	}
	renew := func() (pairing.Key, error) {
		k := pairing.NewKey()
		return k, save(k)
	}
	res, err := pc.PairKey(ctx, hub, code, st.Config().MachineID, key, renew, waiting)
	if err != nil {
		if pairing.Final(err) {
			_ = st.DeleteSecret(store.SecretPendingPair)
			if uerr := st.Update(func(c *store.Config) { c.PairCodeRefused = hash }); uerr != nil {
				a.log.Warn("the refused pairing code could not be noted", "err", uerr.Error())
			}
		}
		return nil, err
	}
	if err := st.SavePairing(res.Hub, res.MachineID, res.Slug, res.KeyID, res.Key); err != nil {
		// The pending key stays: the next start presents it again and the hub answers the same.
		a.log.Error("pairing not saved", "err", err.Error())
		return nil, &pairing.Error{Problem: pairing.ProblemStore}
	}
	_ = st.DeleteSecret(store.SecretPendingPair)
	_ = st.Update(func(c *store.Config) { c.PairCodeRefused = "" })
	a.log.Info("paired by the code set at deploy", "machine_id", res.MachineID, "slug", res.Slug, "key_id", res.KeyID) // never the key
	a.Connect(res.Hub, res.Key)
	return res, nil
}
