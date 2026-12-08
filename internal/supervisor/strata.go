package supervisor

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/cheetahrunout/cr-agent/internal/protocol"
	"github.com/cheetahrunout/cr-agent/internal/stratalock"
)

// StrataLaunch is everything a Strata start needs (rulings B85 and B89). Every path is one the agent resolved itself: the
// install folder from its own layout, the pack's files from its own model index; none comes from the hub (§9.2).
type StrataLaunch struct {
	Dir    string           // the Strata install: control\ and components\, every file checked against strata.lock
	Bridge string           // crbridge.exe, shipped and signed with the agent
	Pack   *stratalock.Pack // the pack, from the lock
	// The pack's files on this PC: the .strata model, the PLE table, the MTP pack, and the folder that holds the four
	// tokenizer files (named "tokenizer", as in the repo: the conversion writes the folder's name into its output).
	Model, PLE, MTP, Tokenizer string
	// RAMReserveMiB is what the engine keeps free of the PC's RAM (--ram-reserve-mib); VRAMReserveMB what it keeps free of
	// the card (--vram-reserve, in MB as the engine reads it).
	RAMReserveMiB int64
	VRAMReserveMB int64
}

// StrataVRAMReserveMB is the card memory the engine keeps free: Control's own value for a Windows display card, and what
// every run of the spike used (docs/strata-spike.md, section B).
const StrataVRAMReserveMB = 1536

// CheckStrataSettings refuses (never clamps) a setting a Strata load cannot honour, against the pack's own bounds from the
// lock. The schema bounds came first (Settings.Validate). The fields that are llama.cpp's alone must say nothing Strata
// would silently ignore: the layers are all on the card or tiered by the engine itself, so gpu_layers must be "all", and
// n_cpu_moe and chat_template must be absent. threads and flash_attn are accepted as the schema bounds them and not used.
func CheckStrataSettings(s protocol.Settings, p *stratalock.Pack) *protocol.FieldError {
	if fe := s.Validate(); fe != nil {
		return fe
	}
	switch {
	case !p.KnowsKV(s.KVType):
		return &protocol.FieldError{Field: "kv_type", Msg: "this engine takes " + joinKV(p.KVTypes)}
	case s.Ctx > p.CtxMax:
		return &protocol.FieldError{Field: "ctx", Msg: fmt.Sprintf("must be 4096..%d", p.CtxMax)}
	case Slots(s) > p.MaxParallel:
		return &protocol.FieldError{Field: "parallel", Msg: fmt.Sprintf("must be 1..%d", p.MaxParallel)}
	case s.Ctx/Slots(s) < 4096:
		return &protocol.FieldError{Field: "ctx", Msg: "each person needs at least 4096"}
	case !s.GPULayers.All:
		return &protocol.FieldError{Field: "gpu_layers", Msg: "Strata places the layers itself: must be \"all\""}
	case s.NCPUMoE != nil && *s.NCPUMoE != 0:
		return &protocol.FieldError{Field: "n_cpu_moe", Msg: "Strata places the experts itself: must be absent"}
	case s.ChatTemplate != "":
		return &protocol.FieldError{Field: "chat_template", Msg: "a Strata pack brings its own template: must be absent"}
	case s.Drafting() && !p.Drafting:
		return &protocol.FieldError{Field: "draft", Msg: "this pack cannot draft ahead"}
	}
	return nil
}

func joinKV(kv []string) string {
	out := ""
	for i, k := range kv {
		if i > 0 {
			out += ", "
		}
		out += k
	}
	return out
}

// StrataDrafts reports whether a Strata load drafts ahead: asked for, and one person only. With more than one slot Strata
// makes no drafts (measured: draft_n 0 with 2 and 16 slots, docs/strata-spike.md section C), so the MTP pack is not loaded
// then and settings_in_use says draft "off".
func StrataDrafts(s protocol.Settings) bool { return s.Drafting() && Slots(s) == 1 }

// StrataPerSlotCtx is the context of one person: the total divided by the people, as B74 does for llama.cpp. --max-ctx is
// Strata's context per slot.
func StrataPerSlotCtx(s protocol.Settings) int { return s.Ctx / Slots(s) }

// strataPaths are the folders of one start, all inside the container's own folder.
type strataPaths struct {
	Root      string // st-<random>: the start's own folder, removed at the stop
	Config    string // the run config
	Log       string // the engine's log, Strata's "log" key
	CUDACache string // shared by the starts of one agent run, so only the first start compiles the kernels
	Tokenizer string // the converted tokenizer the server reads
}

// StrataRunConfig is the run config the agent writes for Strata's server, from typed values only: what Strata's own setup
// would write, with every folder inside the container, the per-launch key, the engine named by path, pictures, the Loop
// and DFlash2 off, and the memory flags the agent chose. Its keys are the ones the spike's working configs held.
func StrataRunConfig(l *StrataLaunch, s protocol.Settings, paths strataPaths, port int, key string, gpu int) ([]byte, error) {
	args := []string{
		"--model", l.Model,
		"--ple-gguf", l.PLE,
		"--max-ctx", strconv.Itoa(StrataPerSlotCtx(s)),
		"--kv", s.KVType,
		"--vram-reserve", strconv.FormatInt(l.VRAMReserveMB, 10),
	}
	if l.RAMReserveMiB > 0 {
		args = append(args, "--ram-reserve-mib", strconv.FormatInt(l.RAMReserveMiB, 10))
	}
	cfg := map[string]any{
		"exe":                 filepath.Join(l.Dir, filepath.FromSlash(stratalock.Pinned().Run.Engine)),
		"args":                args,
		"cwd":                 filepath.Join(l.Dir, filepath.FromSlash(stratalock.Pinned().Run.Control)),
		"tokenizer":           paths.Tokenizer,
		"model_name":          l.Pack.ModelName,
		"arch":                l.Pack.Arch,
		"log":                 paths.Log,
		"lib_dirs":            []string{},
		"port":                port,
		"host":                "127.0.0.1",
		"api_key":             key,
		"drafting":            "off", // DFlash2, a second drafter: never
		"effort":              "off",
		"thinking":            "off",
		"ui_thinking_written": "off",
		"gpu":                 gpu,
		"gpus_asked":          true,
		"open_browser":        false,
		"state_epoch":         1,
		"qwen4_mtp_mode":      "off",
	}
	if StrataDrafts(s) {
		cfg["qwen4_mtp"], cfg["qwen4_mtp_mode"] = l.MTP, "on"
	}
	return json.MarshalIndent(cfg, "", " ")
}

// StrataServerArgs is the server's command line after python.exe: Python isolated (-I: no user site, no PYTHON* variables,
// no script folder on the path; -B: no bytecode written; -u: unbuffered, so the filter sees each line when it is said;
// -X utf8 in place of PYTHONUTF8, which -I ignores), the server script named by path, the run config, 127.0.0.1 and the
// port, --offline, and the people at once.
func StrataServerArgs(server, config string, port int, s protocol.Settings) []string {
	return []string{"-I", "-B", "-u", "-X", "utf8", server,
		"--engine", "strata", "--config", config, "--host", "127.0.0.1", "--port", strconv.Itoa(port),
		"--offline", "--parallel", strconv.Itoa(Slots(s))}
}

// strataEnv is what a Strata start adds to the allowlisted environment: every folder Strata writes inside the container's
// own folder, and every fetch, update and telemetry switch off.
func strataEnv(root, cuda, components string) []string {
	d := func(name string) string { return filepath.Join(root, name) }
	return []string{
		"STRATA_HOME=" + d("home"), "USERPROFILE=" + d("home"), "HOME=" + d("home"),
		"APPDATA=" + d("appdata"), "LOCALAPPDATA=" + d("local"), "TEMP=" + d("temp"), "TMP=" + d("temp"),
		"STRATA_COMPONENTS_DIR=" + components, "STRATA_RUNTIME_DIR=" + d("runtime"), "STRATA_STATE_DIR=" + d("state"),
		"STRATA_PROFILE_DIR=" + d("profiles"), "STRATA_INSTALL_DIR=" + d("install"), "STRATA_DATA_DIR=" + d("data"),
		"STRATA_TUNE_DIR=" + d("tune"), "STRATA_TIMESKIP_DIR=" + d("timeskip"), "STRATA_SETTINGS_FILE=" + d("settings.json"),
		"CUDA_CACHE_PATH=" + cuda,
		"STRATA_NO_ACQUIRE=1", "STRATA_UPDATE_CHECK=0", "STRATA_OFFLINE=1", "HF_HUB_OFFLINE=1", "HF_HUB_DISABLE_TELEMETRY=1",
		"DO_NOT_TRACK=1", "STRATA_NO_AUTO_CONVERSATION_CACHE=1",
	}
}

// strataDirs are the folders strataEnv names, made before the start.
var strataDirs = []string{"home", "appdata", "local", "temp", "runtime", "state", "profiles", "install", "data", "tune", "timeskip"}

// tokenizerCode converts the pack's four Hugging Face tokenizer files with Strata's own code, as its setup does
// (qwen4_tokenizer_dir: strata_tokenizer.extract_hf with pre "qwen35"). It is fixed text; its three arguments are paths the
// agent resolved: Control's tools folder, the pack's tokenizer folder, and the output folder in the container.
const tokenizerCode = "import sys; sys.path.insert(0, sys.argv[1]); import strata_tokenizer as S; S.extract_hf(sys.argv[2], sys.argv[3], pre='qwen35')"
