/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

package ledger

import (
	"bufio"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// AckPrefix starts every line the writer logs for an acknowledged insert:
// "ACK <writer> <seq> <unix time in nanoseconds>"
const AckPrefix = "ACK"

// Key identifies one row of the ledger table
type Key struct {
	Writer string
	Seq    int64
}

// String returns the key as "writer/seq"
func (k Key) String() string {
	return fmt.Sprintf("%s/%d", k.Writer, k.Seq)
}

// Ack is an insert acknowledged to the writer
type Ack struct {
	Key
	// At is when the writer received the acknowledgement, on the writer's clock
	At time.Time
}

// ParseAcks reads the acknowledged inserts from the writer's log. Lines that do
// not start with AckPrefix are ignored.
func ParseAcks(log string) ([]Ack, error) {
	var acks []Ack
	scanner := bufio.NewScanner(strings.NewReader(log))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 0 || fields[0] != AckPrefix {
			continue
		}
		if len(fields) != 4 {
			return nil, fmt.Errorf("malformed acknowledgement %q", scanner.Text())
		}
		seq, err := strconv.ParseInt(fields[2], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed sequence in %q: %w", scanner.Text(), err)
		}
		nanos, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed timestamp in %q: %w", scanner.Text(), err)
		}
		acks = append(acks, Ack{Key: Key{Writer: fields[1], Seq: seq}, At: time.Unix(0, nanos)})
	}
	return acks, scanner.Err()
}

// ParseRows reads the rows of "SELECT writer, seq FROM ledger" as printed by
// psql in unaligned mode ("writer|seq", one per line)
func ParseRows(out string) (map[Key]struct{}, error) {
	rows := make(map[Key]struct{})
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		writer, rawSeq, found := strings.Cut(line, "|")
		if !found {
			return nil, fmt.Errorf("malformed row %q", line)
		}
		seq, err := strconv.ParseInt(rawSeq, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("malformed sequence in row %q: %w", line, err)
		}
		rows[Key{Writer: writer, Seq: seq}] = struct{}{}
	}
	return rows, scanner.Err()
}

// Handover describes the writes acknowledged around a fault on the primary
type Handover struct {
	// LastOld is the last write acknowledged by the old primary
	LastOld Ack
	// FirstNew is the first write acknowledged by any other instance, nil
	// when no other instance acknowledged a write, i.e. there was no failover
	FirstNew *Ack
}

// Failover tells whether another instance acknowledged writes
func (h Handover) Failover() bool {
	return h.FirstNew != nil
}

// Margin is the time between the old primary's last acknowledged write and the
// first write acknowledged by another instance. It is not positive when the
// two primaries both acknowledged writes at the same time, and zero when there
// was no failover. The time of a write is when the writer received the
// acknowledgement, after the commit: this can only shrink the margin, never
// invent one.
func (h Handover) Margin() time.Duration {
	if h.FirstNew == nil {
		return 0
	}
	return h.FirstNew.At.Sub(h.LastOld.At)
}

// FindHandover finds the last write acknowledged by oldPrimary and the first
// one acknowledged by any other writer. It fails when the old primary
// acknowledged no write, as there is then nothing to compare. The last write
// is searched in the whole log: if the old primary acknowledges writes again
// after another instance did, the margin is not positive.
func FindHandover(acks []Ack, oldPrimary string) (Handover, error) {
	var h Handover
	foundOld := false
	for _, ack := range acks {
		if ack.Writer == oldPrimary {
			if !foundOld || ack.At.After(h.LastOld.At) {
				h.LastOld, foundOld = ack, true
			}
			continue
		}
		if h.FirstNew == nil || ack.At.Before(h.FirstNew.At) {
			first := ack
			h.FirstNew = &first
		}
	}
	if !foundOld {
		return Handover{}, fmt.Errorf("no write was acknowledged by the old primary %q", oldPrimary)
	}
	return h, nil
}

// Missing returns the acknowledged writes that are not among rows
func Missing(acks []Ack, rows map[Key]struct{}) []Key {
	var missing []Key
	for _, ack := range acks {
		if _, ok := rows[ack.Key]; !ok {
			missing = append(missing, ack.Key)
		}
	}
	return missing
}
