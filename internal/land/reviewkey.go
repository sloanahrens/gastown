package land

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
)

// absentSHA is fileSHA's answer for a file that does not exist. A digest is 64
// hex digits, so the word never collides with one (gt-vq81d1).
const absentSHA = "absent"

// fileSHA is the hex sha256 of the file at path, or absentSHA when no file is
// there. Any other read failure is an error: an unreadable input never reads as
// absent (gt-vq81d1).
func fileSHA(path string) (string, error) {
	return fileSHAFrom(os.ReadFile, path)
}

// fileSHAFrom is fileSHA over the read it is given, so a test can make the read
// fail without touching the filesystem (gt-vq81d1).
func fileSHAFrom(read func(string) ([]byte, error), path string) (string, error) {
	data, err := read(path)
	if errors.Is(err, fs.ErrNotExist) {
		return absentSHA, nil
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", path, err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

// omRepoConfigAt is the text of .om.json at base and the text of the file its
// context_file key names, both read through g. base is the landing's base
// commit, the one OMThresholdAt reads the bar from. A missing context_file key
// gives an empty contextFile and no error. A missing .om.json, invalid JSON, an
// empty context_file value, or a named file that is missing or unreadable is an
// error, and both texts come back empty (gt-vq81d1).
func omRepoConfigAt(g Repo, base string) (omJSON, contextFile string, err error) {
	if g == nil {
		return "", "", fmt.Errorf("reading %s at %s: no repository to read it from", omConfigFile, base)
	}
	omJSON, err = g.ShowFileAtRev(base, omConfigFile)
	if err != nil {
		return "", "", fmt.Errorf("reading %s at %s: %w", omConfigFile, base, err)
	}
	name, present, err := omContextFileOf([]byte(omJSON))
	if err != nil {
		return "", "", fmt.Errorf("%s at %s: %w", omConfigFile, base, err)
	}
	if !present {
		return omJSON, "", nil
	}
	if name == "" {
		return "", "", fmt.Errorf("%s at %s names an empty context_file", omConfigFile, base)
	}
	contextFile, err = g.ShowFileAtRev(base, name)
	if err != nil {
		return "", "", fmt.Errorf("reading context_file %s at %s: %w", name, base, err)
	}
	return omJSON, contextFile, nil
}

// omContextFileOf parses the context_file key out of one .om.json's bytes.
// present is false when the key is absent, the one case that names no file;
// an empty value is present with an empty name. Invalid JSON is an error
// (gt-afstjz).
func omContextFileOf(data []byte) (name string, present bool, err error) {
	var cfg struct {
		ContextFile *string `json:"context_file"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return "", false, fmt.Errorf("parsing %s: %w", omConfigFile, err)
	}
	if cfg.ContextFile == nil {
		return "", false, nil
	}
	return *cfg.ContextFile, true, nil
}

// reviewDigestFn is how a review key turns the input om is given into
// InputDigest. reviewKey passes ReviewInputDigest; reviewKeyFrom takes another
// so a test can make the digest fail, which no ReviewInput value can
// (gt-5u2pmc).
type reviewDigestFn func(in ReviewInput, flags []string, omJSON, contextFile, target string) (string, error)

// reviewKey is the key a stored review of w must match, and the paths the
// bead's diff touches: the git facts, the om binary, and the digest of the
// input om is given (gt-0lys4u). wt is checked out at merged, the merge of
// w's head onto base, and g is the repository the base's .om.json and the
// context_file it names are read from.
//
// Every failure returns an error, which a caller treats as a miss: a key it
// could not compute is never a key it may reuse (gt-pdusl8).
func (l *Lander) reviewKey(ctx context.Context, g, wt Repo, w Work, in ReviewInput, base, merged string) (ReviewKey, []string, error) {
	return l.reviewKeyFrom(ReviewInputDigest, ctx, g, wt, w, in, base, merged)
}

// reviewKeyFrom is reviewKey with the digest injected, the way fileSHAFrom is
// fileSHA over its read (gt-5u2pmc).
func (l *Lander) reviewKeyFrom(digestFn reviewDigestFn, ctx context.Context, g, wt Repo, w Work, in ReviewInput, base, merged string) (ReviewKey, []string, error) {
	patchID, err := wt.PatchIDZeroContext(base, merged)
	if err != nil {
		return ReviewKey{}, nil, fmt.Errorf("review key: patch-id of %s..%s: %w", base, merged, err)
	}
	touched, err := wt.DiffNameOnly(base, merged)
	if err != nil {
		return ReviewKey{}, nil, fmt.Errorf("review key: changed paths of %s..%s: %w", base, merged, err)
	}
	prober, ok := l.Reviewer.(VersionProber)
	if !ok {
		return ReviewKey{}, nil, fmt.Errorf("review key: %T cannot be asked om's version", l.Reviewer)
	}
	configHash, err := fileSHA(l.OMConfigPath)
	if err != nil {
		return ReviewKey{}, nil, fmt.Errorf("review key: om config: %w", err)
	}
	bar, err := OMThresholdAt(g, base)
	if err != nil {
		return ReviewKey{}, nil, fmt.Errorf("review key: review bar at %s: %w", base, err)
	}
	// The texts om is given and the digest of its input are one thing: a text
	// that will not read leaves no digest, so both failures return together.
	var digest string
	omJSON, contextFile, err := omRepoConfigAt(g, base)
	if err == nil {
		digest, err = digestFn(in, ExpectedReviewFlags(in, bar), omJSON, contextFile, w.Target)
	}
	if err != nil {
		return ReviewKey{}, nil, fmt.Errorf("review key: om's input at %s: %w", base, err)
	}
	return ReviewKey{
		Bead:         w.BeadID,
		Head:         w.Head,
		PatchID:      patchID,
		OMVersion:    prober.OMVersion(ctx, in),
		OMConfigHash: configHash,
		InputDigest:  digest,
	}, touched, nil
}
