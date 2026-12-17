package web

import (
	"encoding/hex"
	"net/http"
	"sort"
	"time"

	"github.com/dustin/go-humanize"
	"github.com/skunkwerks/icy/pkg/backend"
)

// releaseFileRow is one file on the releases page.
type releaseFileRow struct {
	Name     string
	URL      string
	Size     string
	SHA256   string
	Uploaded time.Time
	// Commit is the commit the tag pointed at when the file was uploaded,
	// in short form, with a link to it. Both are empty for an older file.
	Commit    string
	CommitURL string
}

// releaseRow is one release, the files of one tag.
type releaseRow struct {
	Tag     string
	Anchor  string
	TreeURL string
	Short   string
	Deleted bool
	// Moved is whether the tag now points at another commit than it did
	// when one of the files was uploaded.
	Moved  bool
	Files  []releaseFileRow
	newest time.Time
}

// releaseAnchor is the id of a release section. It is the tag in hex, so
// any tag gives a valid id and the refs page can link to it.
func releaseAnchor(tag string) string {
	return "tag-" + hex.EncodeToString([]byte(tag))
}

// releases renders every release of the repository, the one with the
// newest upload first.
func (c *repoCtx) releases(rest string) {
	ctx := c.r.Context()
	cfg := c.cfg()
	if !cfg.Releases.Enabled || rest != "" {
		c.notFound()
		return
	}
	be := backend.FromContext(ctx)
	assets, err := be.ReleaseAssets(ctx, c.repo)
	if err != nil {
		c.internalError(err)
		return
	}

	// One git call resolves every tag, however many releases there are.
	var commits map[string]string
	if len(assets) > 0 {
		if commits, err = be.ReleaseTagCommits(ctx, c.repo); err != nil {
			c.internalError(err)
			return
		}
	}

	name := c.repo.Name()
	byTag := map[string]*releaseRow{}
	var rows []*releaseRow
	for _, a := range assets {
		row := byTag[a.Tag]
		if row == nil {
			row = &releaseRow{Tag: a.Tag, Anchor: releaseAnchor(a.Tag)}
			if id, ok := commits[a.Tag]; ok {
				row.TreeURL = pageURL(name, "tree", "", a.Tag)
				row.Short = shortID(id)
			} else {
				row.Deleted = true
			}
			byTag[a.Tag] = row
			rows = append(rows, row)
		}
		file := releaseFileRow{
			Name:     a.Name,
			URL:      releaseFileURL(name, a.Tag, a.Name),
			Size:     humanize.IBytes(uint64(a.Size)), //nolint:gosec
			SHA256:   a.SHA256,
			Uploaded: a.CreatedAt,
		}
		if a.Commit != "" {
			file.Commit = shortID(a.Commit)
			file.CommitURL = pageURL(name, "commit", a.Commit, "")
			if now, ok := commits[a.Tag]; ok && now != a.Commit {
				row.Moved = true
			}
		}
		row.Files = append(row.Files, file)
		if a.CreatedAt.After(row.newest) {
			row.newest = a.CreatedAt
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if !rows[i].newest.Equal(rows[j].newest) {
			return rows[i].newest.After(rows[j].newest)
		}
		return rows[i].Tag > rows[j].Tag
	})

	pg := c.page("releases", "releases")
	pg.Body = struct {
		Releases []*releaseRow
		Example  string
	}{rows, "curl -fsS -T FILE -H \"Authorization: token $ICY_TOKEN\" " + cfg.HTTP.PublicURL + releaseFileURL(name, "TAG", "FILE")}
	c.ui.render(c.w, c.r, http.StatusOK, "releases", pg)
}

// releaseTags returns the tags of the repository that have a release, or
// nil when releases are off.
func (c *repoCtx) releaseTags() map[string]bool {
	ctx := c.r.Context()
	if !c.cfg().Releases.Enabled {
		return nil
	}
	assets, err := backend.FromContext(ctx).ReleaseAssets(ctx, c.repo)
	if err != nil {
		c.logger().Error("failed to list release files", "repo", c.repo.Name(), "err", err)
		return nil
	}
	tags := map[string]bool{}
	for _, a := range assets {
		tags[a.Tag] = true
	}
	return tags
}
