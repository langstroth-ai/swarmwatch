package ligus

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// Ligus identities never reach the store raw (DESIGN.md §11, maintainer
// decision O4). Every workspace, device, host, agent and coordinator
// holder id in a fact (Ligus already exports device ids and the workspace
// as short hashes) is replaced, as soon as the fact is decoded and before
// anything is mapped, by a keyed pseudonym:
//
//	PseudoID = UUIDv8(HMAC-SHA256(IdentKey(salt), "ligus|id|" + raw))
//
// It is the same keyed scheme as ident's opaque hash (SEC-06), under its
// own domain label. Because the raw id is replaced at the boundary, the
// mapper state (and so the checkpoint), spans, events, edge hints, ligus_*
// rows, colony views, claims and alerts all see one consistent pseudonym
// per raw id, and every join between them still works. The UUID shape
// (version nibble 8, never used by Ligus, which mints v4 ids and v5 config
// session ids) keeps the id checks of the mapping unchanged and marks the
// value as a swarmwatch pseudonym.
//
// Agent display names are not kept at all: a person can name an agent
// after themselves or a customer. Agents are shown by AgentLabel, a short
// label derived from the pseudonym; people who want names set aliases in
// the UI, which keeps them in the viewer's browser only (docs/DESIGN.md
// §9, §11).

// PrimaryAgent is the label of a chat's primary runtime (a reply with no
// responder id, or a flow agent key of "primary").
const PrimaryAgent = "primary"

// PseudoID returns the keyed pseudonym of a raw Ligus id ("" stays "").
// key is MapperConfig.HashKey; with no key (tests, fixtures) it falls back
// to an unkeyed hash, exactly as ident does. UUIDs are compared
// case-insensitively, as Ligus parses them.
func PseudoID(key []byte, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if uuidRE.MatchString(raw) {
		raw = strings.ToLower(raw)
	}
	var sum []byte
	if len(key) == 0 {
		s := sha256.Sum256([]byte("ligus|id|" + raw))
		sum = s[:]
	} else {
		h := hmac.New(sha256.New, key)
		h.Write([]byte("ligus|id|" + raw))
		sum = h.Sum(nil)
	}
	b := sum[:16]
	b[6] = b[6]&0x0f | 0x80 // version 8: custom
	b[8] = b[8]&0x3f | 0x80 // RFC 9562 variant
	x := hex.EncodeToString(b)
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}

// AgentLabel is the display label of a pseudonymous agent id: "agent-"
// and the first six hex digits of the pseudonym, or PrimaryAgent for the
// chat's primary runtime. It is stable per install and reveals nothing the
// pseudonym doesn't; it is a label, never a key (rows join on the id).
func AgentLabel(pid string) string {
	if pid == "" || pid == PrimaryAgent {
		return PrimaryAgent
	}
	return "agent-" + strings.ReplaceAll(pid, "-", "")[:6]
}

// pid pseudonymises one raw id with the mapper's key.
func (m *Mapper) pid(raw string) string { return PseudoID(m.cfg.HashKey, raw) }

// agentKey pseudonymises a flow agent key: an agent id, or "primary".
func (m *Mapper) agentKey(raw string) string {
	if strings.TrimSpace(raw) == PrimaryAgent {
		return PrimaryAgent
	}
	return m.pid(raw)
}
