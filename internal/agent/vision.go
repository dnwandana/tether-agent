package agent

import (
	"path/filepath"
	"strings"

	"github.com/dnwandana/tether-agent/internal/provider"
	"github.com/dnwandana/tether-agent/internal/sessions"
	"github.com/dnwandana/tether-agent/internal/tools"
)

// visionInput applies the vision rule to the user message of a turn. It returns
// the text to save and the images to send inline. Each image of the turn gets an
// "[image: <path>]" marker in the text, so the transcript keeps only the paths.
//   - The provider entry of the session has vision: true. The images of the turn and the
//     files of the markers in text go inline.
//   - Else no image goes inline, and the markers stay as text for view_image.
//   - When no vision provider exists, each marker becomes NoVisionMarker.
func (a *Agent) visionInput(s *sessions.Session, text string, images []provider.Image) (string, []provider.Image) {
	cfg := a.config()
	content := text
	for _, img := range images {
		marker := "[image]"
		if img.Path != "" {
			marker = "[image: " + img.Path + "]"
		}
		if img.Path == "" || !strings.Contains(content, marker) {
			if content != "" {
				content += "\n"
			}
			content += marker
		}
	}
	if cfg.Providers[a.providerEntry(s)].Vision {
		out := append([]provider.Image(nil), images...)
		have := map[string]bool{}
		for _, img := range images {
			have[img.Path] = true
		}
		for _, p := range tools.ImagesFromMarkers(text) {
			if have[p] {
				continue
			}
			have[p] = true
			if !inFolder(a.MediaInbox, p) {
				a.logger().Debug("agent: an image marker is outside the media inbox, so it does not load", "path", p)
				continue
			}
			img, err := tools.LoadImageFile(p, int64(cfg.Media.VisionMaxBytes))
			if err != nil {
				a.logger().Warn("agent: the image of a marker does not go inline", "path", p, "err", err.Error())
				continue
			}
			out = append(out, img)
		}
		return content, out
	}
	if _, ok := tools.VisionProvider(cfg, a.Chains.All); !ok {
		content = tools.ReplaceImageMarkers(content, tools.NoVisionMarker)
	}
	return content, nil
}

// inFolder reports whether the file p is inside the folder dir, after the
// symbolic links of both paths are resolved.
func inFolder(dir, p string) bool {
	if dir == "" || !filepath.IsAbs(p) {
		return false
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		real = filepath.Clean(dir)
	}
	target, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(real, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
