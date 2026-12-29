// SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
// SPDX-License-Identifier: MIT

package relay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"
	"sync"

	"github.com/xogium/skywave/internal/art"
	"github.com/xogium/skywave/internal/meta"
	"github.com/xogium/skywave/internal/netx"
	"github.com/xogium/skywave/internal/observe"
)

// update is the metadata of one ICY block.
type update struct {
	song string
	// json is the block's json value, or empty.
	json string
	// artURL is the artwork_url the block names, resolved against the
	// stream's URL, or empty.
	artURL string
	// leftOut says why the block's fields, or its artwork_url, were left
	// out, or is nil.
	leftOut error
}

// fields returns the fields of u's json, without artwork_url. Each call
// returns new Fields, so that blocks made on different goroutines share
// nothing.
func (u update) fields() meta.Fields {
	var f meta.Fields
	if u.json != "" {
		// Fields the JSON holds wrongly are left out; the song stays, and
		// leftOut says why.
		if err := meta.ParseEntryJSON(&f, []byte(u.json)); err != nil {
			f = meta.Fields{}
		}
	}
	f.Delete(meta.FieldArtworkURL)
	return f
}

// parseUpdate returns the metadata an upstream's ICY block carries:
// StreamTitle as the song, read as meta.Text reads it, StreamUrl as the
// artwork_url when it is, or resolves against base to, an http or https
// URL, and the fields of json. It reports false for a block without a StreamTitle, which leaves
// the metadata as it was.
func parseUpdate(data []byte, base *url.URL) (update, bool) {
	icy := meta.ParseICY(data)
	if !icy.HasTitle {
		return update{}, false
	}
	// An upstream that is not UTF-8 sends its encoder's code page, which
	// ICY has no way to label.
	u := update{song: meta.Text(icy.Title), json: icy.JSON}
	// The artwork URL is the StreamUrl, or else the json's.
	var artURL string
	if icy.JSON != "" {
		var f meta.Fields
		if err := meta.ParseEntryJSON(&f, []byte(icy.JSON)); err != nil {
			u.leftOut = err
		} else {
			artURL, _ = f.Get(meta.FieldArtworkURL)
		}
	}
	if icy.HasURL {
		artURL = icy.URL
	}
	if artURL != "" {
		// Skywave without a public_url sends the path of its stored
		// art alone.
		if ref, err := base.Parse(artURL); err == nil && meta.CheckArtworkURL(ref.String()) == nil {
			// A StreamUrl beside a json that is full without it has no room.
			f := u.fields()
			if err := f.Set(meta.FieldArtworkURL, ref.String()); err != nil {
				u.leftOut = err
			} else {
				u.artURL = ref.String()
			}
		}
	}
	return u, true
}

// block returns the update as metadata, with artworkURL as its
// artwork_url and holding img, if set.
func (u update) block(artworkURL string, img *art.Image) *meta.Block {
	f := u.fields()
	if artworkURL != "" {
		if img != nil {
			_ = f.SetStoredArtwork(artworkURL) // Only a full Fields refuses, and it has room: parseUpdate checked.
		} else {
			_ = f.Set(meta.FieldArtworkURL, artworkURL) // As above.
		}
	}
	b := meta.NewEntry(u.song, &f)
	if img != nil {
		b.Hold(img)
	}
	return b
}

// metadataBlock returns the block an ICY block makes without its art
// stored, or nil for one without a StreamTitle.
func metadataBlock(data []byte, base *url.URL) *meta.Block {
	u, ok := parseUpdate(data, base)
	if !ok {
		return nil
	}
	return u.block(u.artURL, nil)
}

// metadata applies the ICY blocks of one stream to its mount in order.
// When a block names cover art on the upstream's own host, the image is
// fetched and stored, and the block waits for it, for at most
// ConnectTimeout, so that the title and its art change together. Blocks
// that arrive meanwhile replace one another: only the latest waits.
type metadata struct {
	rn    *runner
	base  *url.URL
	set   func(*meta.Block)
	queue chan update
	wg    sync.WaitGroup
	// last is the latest block queued, without stored art, so that a
	// block repeated every metaint bytes is queued once.
	last *meta.Block
	// warned is set once fields that were left out have been logged.
	warned bool
	// img and imgURL are the image stored last and the URL it came
	// from, which the following titles reuse; failedURL is the URL
	// fetched last without success, which is not tried again.
	img               *art.Image
	imgURL, failedURL string
}

// newMetadata starts applying a stream's metadata with set until ctx
// ends; base is the URL that answered with the stream.
func (rn *runner) newMetadata(ctx context.Context, base *url.URL, set func(*meta.Block)) *metadata {
	md := &metadata{rn: rn, base: base, set: set, queue: make(chan update, 1)}
	md.wg.Go(func() { md.loop(ctx) })
	return md
}

// block takes an ICY block from the stream.
func (md *metadata) block(data []byte) {
	u, ok := parseUpdate(data, md.base)
	if !ok {
		return
	}
	b := u.block(u.artURL, nil)
	if b.Equal(md.last) {
		return
	}
	md.last = b
	if u.leftOut != nil && !md.warned {
		md.warned = true
		md.rn.log.Warn("The relay left out extended metadata fields that its upstream sent with a title, so the mount has the title without them. Further titles of this stream whose fields are left out are not logged.",
			observe.ID("SW-RELAY-FIELDS-LEFT-OUT"), "error", u.leftOut)
	}
	for {
		select {
		case md.queue <- u:
			return
		default:
			select {
			case <-md.queue: // The older update is dropped.
			default:
			}
		}
	}
}

// wait returns once the loop has stopped, after the stream's context
// has ended.
func (md *metadata) wait() { md.wg.Wait() }

func (md *metadata) loop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case u := <-md.queue:
			md.apply(ctx, u)
		}
	}
}

// apply sets u's metadata, with its art stored when the art is on the
// upstream's host and can be fetched.
func (md *metadata) apply(ctx context.Context, u update) {
	store := md.rn.opt.Art
	if u.artURL == "" || store == nil || !md.sameHost(u.artURL) || u.artURL == md.failedURL {
		md.set(u.block(u.artURL, nil))
		return
	}
	if u.artURL != md.imgURL {
		img, err := md.fetch(ctx, u.artURL)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			md.failedURL = u.artURL
			var refused *netx.DestinationError
			if errors.As(err, &refused) {
				md.rn.log.Warn("Skywave refused to connect to an address of this machine or of a private network; server.allow_private_destinations set to true allows it.",
					observe.ID("SW-DESTINATION-REFUSED"), "art_url", redactedString(u.artURL), "error", refused)
			} else {
				md.rn.log.Warn("The relay could not store the cover art its upstream names, so the mount's artwork_url points at the upstream.",
					observe.ID("SW-RELAY-ART-FAILED"), "art_url", redactedString(u.artURL), "error", err)
			}
			md.set(u.block(u.artURL, nil))
			return
		}
		md.img, md.imgURL = img, u.artURL
	}
	md.set(u.block(store.URL(md.img), md.img))
}

// sameHost reports whether the URL s is on the host of the relay_url or
// of the URL that answered with the stream.
func (md *metadata) sameHost(s string) bool {
	u, err := url.Parse(s)
	if err != nil {
		return false
	}
	return md.onHost(u)
}

// onHost reports whether u is on the host of the relay_url or of the URL
// that answered with the stream.
func (md *metadata) onHost(u *url.URL) bool {
	h := u.Hostname()
	return strings.EqualFold(h, md.rn.relay.URL.Hostname()) || strings.EqualFold(h, md.base.Hostname())
}

// artRedirect refuses a redirect of the cover art to another host, so
// that an image is only ever fetched from the upstream's own hosts, as
// its first URL is.
func (md *metadata) artRedirect(next *url.URL) error {
	if !md.onHost(next) {
		return fmt.Errorf("the image's URL redirected to the host %.200q, which is neither relay_url's nor the stream's", next.Hostname())
	}
	return nil
}

// errArtBody reports cover art whose body ended early.
var errArtBody = errors.New("the image ended before its declared length")

// fetch fetches the image at s and stores it for the relay's mount.
func (md *metadata) fetch(ctx context.Context, s string) (*art.Image, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	store := md.rn.opt.Art
	ctx, cancel := context.WithTimeout(ctx, ConnectTimeout)
	defer cancel()
	resp, err := Open(ctx, Request{URL: u, UserAgent: userAgent, Timeout: ConnectTimeout, Dial: md.rn.opt.Dial, TLS: md.rn.opt.TLS, Redirect: md.artRedirect})
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Conn.Close() }() // Read to the end or abandoned.
	deadline, _ := ctx.Deadline()
	if err := resp.Conn.SetReadDeadline(deadline); err != nil {
		return nil, fmt.Errorf("could not set a read deadline: %w", err)
	}
	limit := store.Settings().MaxBytes
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	switch {
	case errors.Is(err, io.ErrUnexpectedEOF):
		return nil, errArtBody
	case err != nil:
		return nil, fmt.Errorf("could not read the image: %w", err)
	case len(data) > limit:
		return nil, art.ErrTooLarge
	}
	m := md.rn.opt.Mounts.Lookup(md.rn.relay.Mount)
	if m == nil {
		return nil, errors.New("the mount does not exist")
	}
	// As for art sent with POST /{mount}/metadata: only the mount's
	// history, and metadata in its buffer or being replaced, name it.
	return store.Put(m.Path(), data, m.Config().MetadataHistory+2)
}

// redactedString returns the URL s as Redacted does, or a fixed text
// when it does not parse.
func redactedString(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return "(unparsable)"
	}
	return Redacted(u)
}
