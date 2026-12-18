package ask

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/MuliaoIO/agent-os-core/envelope"
)

// strictDecode decodes raw into v with no field left over.
func strictDecode(raw json.RawMessage, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

func payloadFor(kind envelope.Kind) any {
	switch kind {
	case envelope.KindGet:
		return &envelope.GetPayload{}
	case envelope.KindGetResult:
		return &envelope.GetResultPayload{}
	case envelope.KindDo:
		return &envelope.DoPayload{}
	case envelope.KindDoResult:
		return &envelope.DoResultPayload{}
	case envelope.KindFollow:
		return &envelope.FollowPayload{}
	case envelope.KindFollowOK:
		return &envelope.FollowOKPayload{}
	case envelope.KindFollowItem:
		return &envelope.FollowItemPayload{}
	case envelope.KindFollowEnd:
		return &envelope.FollowEndPayload{}
	case envelope.KindFollowAck:
		return &envelope.FollowAckPayload{}
	case envelope.KindError:
		return &envelope.ErrorPayload{}
	case envelope.KindMessageIn:
		return &envelope.MessagePayload{}
	}
	return nil
}

// TestRepo_KernelAskSamples reads docs/wire/kernel-ask.samples.json and
// judges every sample through the real types and the real registry.
func TestRepo_KernelAskSamples(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "docs", "wire", "kernel-ask.samples.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		MaxFDs    int `json:"max_fds_per_envelope"`
		Envelopes struct {
			Valid []struct {
				Why  string          `json:"why"`
				Line json.RawMessage `json:"line"`
			} `json:"valid"`
		} `json:"envelopes"`
		Names struct {
			Valid []struct {
				Why   string          `json:"why"`
				Value json.RawMessage `json:"value"`
			} `json:"valid"`
		} `json:"names"`
		Refuse []struct {
			Why  string             `json:"why"`
			As   string             `json:"as"`
			Line json.RawMessage    `json:"line"`
			Code envelope.ErrorCode `json:"code"`
		} `json:"refuse"`
		Tolerate []struct {
			Why     string          `json:"why"`
			Kind    envelope.Kind   `json:"kind"`
			Payload json.RawMessage `json:"payload"`
			ReadsAs json.RawMessage `json:"reads_as"`
			ActsAs  string          `json:"acts_as"`
		} `json:"tolerate"`
		Classes map[envelope.ErrorCode]envelope.ErrorClass `json:"error_classes"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.MaxFDs != envelope.MaxFDsPerEnvelope {
		t.Errorf("max_fds_per_envelope = %d, the kernel says %d", file.MaxFDs, envelope.MaxFDsPerEnvelope)
	}
	n := 0
	kinds := map[envelope.Kind]bool{}
	for _, s := range file.Envelopes.Valid {
		n++
		var env envelope.Envelope
		if err := strictDecode(s.Line, &env); err != nil {
			t.Errorf("%s: envelope: %v", s.Why, err)
			continue
		}
		kinds[env.Kind] = true
		if env.FDs > envelope.MaxFDsPerEnvelope {
			t.Errorf("%s: fds %d over the cap", s.Why, env.FDs)
		}
		p := payloadFor(env.Kind)
		if p == nil {
			t.Errorf("%s: kind %s is not the kernel's", s.Why, env.Kind)
			continue
		}
		if err := strictDecode(env.Payload, p); err != nil {
			t.Errorf("%s: %s payload: %v", s.Why, env.Kind, err)
		}
	}
	for _, k := range []envelope.Kind{envelope.KindGet, envelope.KindGetResult, envelope.KindDo, envelope.KindDoResult,
		envelope.KindFollow, envelope.KindFollowOK, envelope.KindFollowItem, envelope.KindFollowEnd, envelope.KindFollowAck} {
		if !kinds[k] {
			t.Errorf("no valid sample of %s", k)
		}
	}
	for _, s := range file.Names.Valid {
		n++
		var v envelope.NamesValue
		if err := strictDecode(s.Value, &v); err != nil {
			t.Errorf("%s: %v", s.Why, err)
		}
	}

	// The registry the refusals are asked of.
	reg := New(func(ctx context.Context) Role {
		r, _ := ctx.Value(roleKey{}).(Role)
		return r
	})
	reg.Get(envelope.NameInfo{Name: "thing.status", V: []int{1, 2}, Who: envelope.WhoOwner},
		func(ctx context.Context, c Call) (Answer, error) {
			var a struct {
				ID string `json:"id"`
			}
			return Answer{}, c.DecodeArgs(&a)
		})
	reg.Follow(envelope.NameInfo{Name: "thing.rows", V: []int{1}, Who: envelope.WhoOwner, Queue: 2},
		func(ctx context.Context, c Call, f envelope.FollowPayload, s *Stream) error { return nil }, nil)
	for _, s := range file.Refuse {
		n++
		var env envelope.Envelope
		if err := json.Unmarshal(s.Line, &env); err != nil {
			t.Errorf("%s: %v", s.Why, err)
			continue
		}
		role := RoleOwner
		if s.As == "peer" {
			role = RolePeer
		}
		ctx := withRole(context.Background(), role)
		var out envelope.Envelope
		if env.Kind == envelope.KindFollow {
			c, rd, conn := pair(t, reg)
			if err := c.Handle(ctx, ctx, env, nil); err != nil {
				t.Fatal(err)
			}
			out = next(t, rd, conn)
			c.Close()
		} else {
			out, _ = reg.Serve(ctx, env, nil)
		}
		if out.Kind != envelope.KindError {
			t.Errorf("%s: answered %s, want error %s", s.Why, out.Kind, s.Code)
			continue
		}
		var p envelope.ErrorPayload
		_ = json.Unmarshal(out.Payload, &p)
		if p.Code != s.Code || out.CorrelationID != env.ID {
			t.Errorf("%s: answered %s (correlation %q), want %s", s.Why, p.Code, out.CorrelationID, s.Code)
		}
	}
	for _, s := range file.Tolerate {
		n++
		p := payloadFor(s.Kind)
		if err := json.Unmarshal(s.Payload, p); err != nil {
			t.Errorf("%s: %v", s.Why, err)
			continue
		}
		want := payloadFor(s.Kind)
		if err := strictDecode(s.ReadsAs, want); err != nil {
			t.Errorf("%s: reads_as: %v", s.Why, err)
			continue
		}
		if !reflect.DeepEqual(p, want) {
			t.Errorf("%s: read %+v, want %+v", s.Why, p, want)
		}
		if s.ActsAs != "" {
			if got := p.(*envelope.ErrorPayload).EffectiveClass(); string(got) != s.ActsAs {
				t.Errorf("%s: acts as %s, want %s", s.Why, got, s.ActsAs)
			}
		}
	}
	for code, class := range file.Classes {
		n++
		if got := envelope.ClassOf(code); got != class {
			t.Errorf("class of %s = %s, samples say %s", code, got, class)
		}
	}
	if got := envelope.ClassOf("never.heard.of"); got != envelope.ClassCancel {
		t.Errorf("unknown code acts as %s, want cancel", got)
	}
	if n == 0 {
		t.Fatal("no samples read")
	}
}
