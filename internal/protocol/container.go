package protocol

// The container's additions (ruling B86; docs/protocol-1.2-draft.md in the hub repository, section The container).

// ErrUpdateByHost is a container's answer to update: its host pulls a new image; the agent never updates itself there.
const ErrUpdateByHost = "update_by_host"

// ImageInfo is hello.image: the image the agent runs, as the host's compose file names it by digest, and whether that digest
// matched a signed image record the agent verified itself. Sent only from a container.
type ImageInfo struct {
	Digest   string `json:"digest"`  // sha256:<64 hex>
	Version  string `json:"version"` // the signed record's version when verified, else the agent's own
	Verified bool   `json:"verified"`
}
