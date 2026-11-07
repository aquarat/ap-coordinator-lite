package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// IngestAt records an inform payload (decrypted JSON) as if its device had
// sent it at now, without the wire protocol and without a reply. It exists
// for -demo, which feeds simulated APs into a throwaway database
// (internal/demo); the real inform path is ServeHTTP.
func (c *Controller) IngestAt(ctx context.Context, payload []byte, now time.Time) error {
	var inf Inform
	if err := json.Unmarshal(payload, &inf); err != nil {
		return err
	}
	dev, err := c.st.Device(ctx, strings.ToLower(inf.MAC))
	if err != nil {
		return err
	}
	if dev == nil {
		return fmt.Errorf("demo: unknown device %s", inf.MAC)
	}
	c.ingest(ctx, dev, &inf, payload, now)
	return nil
}
