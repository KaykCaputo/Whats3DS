package whatsapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"whats3ds/internal/inbox"
)

const maxAvatarBytes = 512 << 10

func AvatarDue(photo []byte, checked, now int64) bool {
	if len(photo) > 0 {
		return now-checked >= 24*3600
	}
	return now-checked >= 3600
}

func RefreshAvatar(ctx context.Context, c *whatsmeow.Client, httpClient *http.Client, s inbox.Store, jid string) error {
	_, checked, err := s.Avatar(ctx, jid)
	if err != nil {
		return err
	}
	if time.Now().Unix()-checked < 3600 {
		return nil
	}
	j, err := types.ParseJID(jid)
	if err != nil {
		return err
	}
	// Modern accounts use LID addressing for profile queries. Keep the cache
	// keyed by the canonical local identity, but address the request using the
	// verified protocol mapping when available.
	if j.Server == types.DefaultUserServer {
		if lid, lookupErr := c.Store.LIDs.GetLIDForPN(ctx, j); lookupErr != nil {
			return lookupErr
		} else if !lid.IsEmpty() {
			j = lid.ToNonAD()
		}
	}
	p, err := c.GetProfilePictureInfo(ctx, j, &whatsmeow.GetProfilePictureParams{Preview: true})
	if errors.Is(err, whatsmeow.ErrProfilePictureNotSet) || errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized) {
		return s.SetAvatar(ctx, jid, nil, time.Now().Unix())
	}
	if err != nil {
		return err
	}
	if p == nil || p.URL == "" {
		return s.SetAvatar(ctx, jid, nil, time.Now().Unix())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return err
	}
	if req.URL.Scheme != "https" {
		return errors.New("non-HTTPS avatar URL")
	}
	res, err := httpClient.Do(req)
	if err != nil {
		return errors.New("profile photo download failed")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("avatar HTTP %d", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxAvatarBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxAvatarBytes {
		return errors.New("avatar exceeds memory limit")
	}
	rgb, err := inbox.Thumbnail(data)
	if err != nil {
		return err
	}
	return s.SetAvatar(ctx, jid, rgb, time.Now().Unix())
}
