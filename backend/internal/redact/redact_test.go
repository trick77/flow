package redact

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	mrand "math/rand/v2"
	"strings"
	"sync"
	"testing"
)

// flowTok has the shape of a Flow API token: flow_ and 52 lowercase base32 characters.
var flowTok = "flow_" + strings.Repeat("a2b3c4d5", 6) + "z7q2"

func TestString(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"plain", "sandbox flow-abc warm in 3s", "sandbox flow-abc warm in 3s"},
		{"empty", "", ""},
		{"bearer", "Authorization: Bearer abc.DEF-123_x/y+z==", "Authorization: [redacted]"},
		{"bearer any case", "auth bEaReR tok123 done", "auth [redacted] done"},
		{"bearer word alone", "no bearer", "no bearer"},
		{"userinfo", "clone https://x-access-token:s3cr3t@github.com/o/r.git failed",
			"clone https://[redacted]@github.com/o/r.git failed"},
		{"userinfo other scheme", "postgres://user:pw@db:5432/x", "postgres://[redacted]@db:5432/x"},
		{"url without userinfo", "https://github.com/o/r.git", "https://github.com/o/r.git"},
		{"ghp", "token ghp_AbC123xyz end", "token [redacted] end"},
		{"gho", "gho_abc", "[redacted]"},
		{"ghs", "x=ghs_abc-def", "x=[redacted]"},
		{"ghu", "ghu_1", "[redacted]"},
		{"ghr", "ghr_Z9", "[redacted]"},
		{"github_pat", "github_pat_11AAA_bbb", "[redacted]"},
		{"sk-ant", "key sk-ant-api03-AbC_d", "key [redacted]"},
		{"sk deepseek", "key sk-" + strings.Repeat("0123456789abcdef", 2) + " end", "key [redacted] end"},
		{"sk short word", "flag sk-x stays", "flag sk-x stays"},
		{"flow", "token " + flowTok + ", next", "token [redacted], next"},
		{"flow cookie name", "cookie __Host-flow_session missing", "cookie __Host-flow_session missing"},
		{"flow identifier", "counter flow_restart, prefix __Host-flow_", "counter flow_restart, prefix __Host-flow_"},
		{"flow too short", "flow_" + strings.Repeat("a", 51), "flow_" + strings.Repeat("a", 51)},
		{"flow too long", flowTok + "a", flowTok + "a"},
		{"flow upper case", strings.ToUpper(flowTok), strings.ToUpper(flowTok)},
		{"prefix inside a word", "xghp_abc", "xghp_abc"},
		{"bare prefix", "ghp_ alone", "ghp_ alone"},
		{"several", "Bearer a1 and ghp_b2 and https://u:p@h", "[redacted] and [redacted] and https://[redacted]@h"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := String(c.in); got != c.want {
				t.Errorf("String(%q) = %q, want %q", c.in, got, c.want)
			}
		})
	}
}

const (
	secret = "s3cr3t-value-long"
	// special holds every byte an encoder may escape: quote, backslash, newline, HTML characters, non-ASCII.
	special = "pässw\"ord\\<&>\nline2-long-enough"
	// known40 is a 40-byte known value.
	known40 = "Zq8vN2pL5xR7tK4wY1mB6hJ3cF9gD0sA-e_Tu7Qi"
)

// Realistic tokens of every shape.
var (
	ghp    = "ghp_" + strings.Repeat("Ab3dE5gH7j", 3) + "K9m2Np"
	ghu    = "ghu_" + strings.Repeat("a1B2c3", 6)
	ghs    = "ghs_" + strings.Repeat("Z9y8X7", 6)
	pat    = "github_pat_" + strings.Repeat("Ab3dE5gH7j", 8) + "_x"
	skAnt  = "sk-ant-api03-" + strings.Repeat("Ab3dE5gH7j", 9) + "K9m-_"
	skProj = "sk-proj-" + strings.Repeat("Ab3dE5gH7j", 4) + "K9m2Np7Q"
	skHex  = "sk-" + strings.Repeat("0123456789abcdef", 2)
	// sk106 is a 106-byte sk-ant token.
	sk106 = "sk-ant-api03-" + strings.Repeat("Ab3dE5gH7j", 9) + "K9m"
)

type nested struct {
	Text string         `json:"text"`
	Tags map[string]int `json:"tags"`
}

type doc struct {
	Name   string  `json:"name"`
	Nested nested  `json:"nested"`
	List   []any   `json:"list"`
	Price  float64 `json:"price"`
	OK     bool    `json:"ok"`
	Nil    *int    `json:"nil"`
}

// mk is a json.Marshal payload with name, nested text and a nested object key.
func mk(t testing.TB, name, text, key string) []byte {
	t.Helper()
	b, err := json.Marshal(doc{
		Name:   name,
		Nested: nested{Text: text, Tags: map[string]int{key: 1, "other": 2}},
		List:   []any{"x", 2.5, true, nil},
		Price:  1.5,
		OK:     true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// inner is the marshalled JSON of a nested object holding text, as a string field of another payload would carry it.
func inner(t testing.TB, text string) string {
	t.Helper()
	b, err := json.Marshal(nested{Text: text})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func marshal(t testing.TB, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func set(vals ...string) *Values {
	v := &Values{}
	for _, s := range vals {
		v.Add([]byte(s))
	}
	return v
}

// checkMask runs Mask and checks the result against want plus the invariants every result keeps.
func checkMask(t *testing.T, v *Values, in []byte, want string) {
	t.Helper()
	out := v.Mask(in)
	if string(out) != want {
		t.Errorf("Mask(%s)\n got %s\nwant %s", in, out, want)
	}
	if json.Valid(in) && !json.Valid(out) {
		t.Errorf("Mask(%s) = %s, not valid JSON", in, out)
	}
	if len(out) > len(in) {
		t.Errorf("Mask grew %d → %d bytes", len(in), len(out))
	}
}

// checkSame fails unless Mask returns in itself.
func checkSame(t *testing.T, v *Values, in []byte) {
	t.Helper()
	if out := v.Mask(in); len(out) != len(in) || &out[0] != &in[0] {
		t.Errorf("Mask(%s) = %s, want the input slice", in, out)
	}
}

func TestValuesAdd(t *testing.T) {
	pem := "-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nAbCdEfGhIjKlMnOpQrStUvWxYz012345\n" +
		"-----END PRIVATE KEY-----\n"
	for _, c := range []struct {
		name, add, in, want string
	}{
		{"short ignored", "nine-byte", `{"a":"x nine-byte y"}`, `{"a":"x nine-byte y"}`},
		{"trimmed", "  " + secret + "\n", `{"a":"x ` + secret + ` y"}`, `{"a":"x [redacted] y"}`},
		{"pem line", pem, `{"a":"key AbCdEfGhIjKlMnOpQrStUvWxYz012345 end"}`, `{"a":"key [redacted] end"}`},
		{"pem armor stays", pem, `{"a":"-----BEGIN PRIVATE KEY-----"}`, `{"a":"-----BEGIN PRIVATE KEY-----"}`},
		{"pem whole", pem, string(mk(t, strings.TrimSpace(pem), "", "k")), string(mk(t, Mask, "", "k"))},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkMask(t, set(c.add), []byte(c.in), c.want)
		})
	}
}

func TestValuesAddNoMixedContent(t *testing.T) {
	lines := []string{"--------------------", "====================", "abcdefghijklmnopqrstuvwxyz"}
	v := set("header\n" + strings.Join(lines, "\n") + "\nfooter")
	for _, l := range lines {
		checkSame(t, v, marshal(t, map[string]string{"a": l}))
	}
}

func TestValuesMask(t *testing.T) {
	v := set(secret, special)
	for _, c := range []struct {
		name     string
		in, want []byte
	}{
		{"string field", mk(t, "pre "+secret+" post", "t", "k"), mk(t, "pre [redacted] post", "t", "k")},
		{"nested field", mk(t, "n", secret, "k"), mk(t, "n", Mask, "k")},
		{"object key stays", mk(t, "n", "t", "k-"+secret), mk(t, "n", "t", "k-"+secret)},
		{"special", mk(t, "a "+special+" b", "t", "k"), mk(t, "a [redacted] b", "t", "k")},
		{"special key stays", mk(t, "n", "t", "z-"+special), mk(t, "n", "t", "z-"+special)},
		{"double encoded", mk(t, inner(t, "x "+special+" y"), "t", "k"), mk(t, inner(t, "x [redacted] y"), "t", "k")},
		{"double encoded plain", mk(t, inner(t, secret), "t", "k"), mk(t, inner(t, Mask), "t", "k")},
		{"JSON.stringify", []byte(`{"b":"x pässw\"ord\\<&>\nline2-long-enough y","a":1.50}`),
			[]byte(`{"b":"x [redacted] y","a":1.50}`)},
		{"verbatim outside",
			[]byte(`{"z": 1.50, "a":[1e3 , true,null], "s":"has ` + secret + `", "h":"` + "\\u003c" + `ok\/"}`),
			[]byte(`{"z": 1.50, "a":[1e3 , true,null], "s":"has [redacted]", "h":"` + "\\u003c" + `ok\/"}`)},
		{"top-level string", []byte(`"` + secret + `"`), []byte(`"[redacted]"`)},
		{"token after newline", mk(t, "line\n"+ghu, "t", "k"), mk(t, "line\n[redacted]", "t", "k")},
		{"short token beside long", mk(t, "ghu_1 and "+ghu, "t", "k"), mk(t, "ghu_1 and [redacted]", "t", "k")},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkMask(t, v, c.in, string(c.want))
		})
	}
}

func TestValuesMaskTokens(t *testing.T) {
	for _, tok := range []string{ghp, ghu, ghs, pat, skAnt, skProj, skHex, flowTok} {
		for _, c := range []struct{ name, in, want string }{
			{"alone", `{"a":"` + tok + `"}`, `{"a":"[redacted]"}`},
			{"spaced", `{"a":"key ` + tok + ` end"}`, `{"a":"key [redacted] end"}`},
			{"ansi", `{"a":"\u001b[32m` + tok + `\u001b[0m"}`, `{"a":"\u001b[32m[redacted]\u001b[0m"}`},
			{"TOKEN_", `{"a":"TOKEN_` + tok + `"}`, `{"a":"TOKEN_[redacted]"}`},
			{"x", `{"a":"x` + tok + `"}`, `{"a":"x[redacted]"}`},
			{"double encoded", `{"raw":"{\"out\":\"line1\\n` + tok + `\\n\"}"}`,
				`{"raw":"{\"out\":\"line1\\n[redacted]\\n\"}"}`},
		} {
			t.Run(tok[:4]+" "+c.name, func(t *testing.T) {
				checkMask(t, nil, []byte(c.in), c.want)
				checkMask(t, set(secret), []byte(c.in), c.want)
			})
		}
	}
}

func TestValuesMaskPrefix(t *testing.T) {
	v := set("abcdefghij", "abcdefghijKLMNOP")
	checkMask(t, v, []byte(`{"a":"x abcdefghijKLMNOP y abcdefghij"}`), `{"a":"x [redacted] y [redacted]"}`)
}

func TestValuesMaskNoProbe(t *testing.T) {
	v := set("<<<<>>>>&&")
	checkMask(t, v, mk(t, "x <<<<>>>>&& y", "t", "k"), string(mk(t, "x [redacted] y", "t", "k")))
	checkMask(t, v, []byte(`{"a":"x <<<<>>>>&& y"}`), `{"a":"x [redacted] y"}`)
}

func TestValuesMaskUnchanged(t *testing.T) {
	sets := map[string]*Values{"nil": nil, "empty": {}, "filled": set(secret, special, "another-secret-1")}
	for _, in := range []string{
		string(mk(t, "nothing here", "t", "k")),
		`{"a":"ghu_1 and sk-x"}`,
		`{"a":"the bearer token is here"}`,
		`{"a":"https://user:pw@host/"}`,
		`{"a":"sk-ant-"}`,
		`{"a":"` + secret + `"`, // invalid JSON
		`not json ` + ghu,
		`{"a":"github_pat_flow_deploy github_pat_for_actions_runner"}`,
		`{"a":"sk-` + `1234-fix-login-redirect ghs_client_id"}`,
		`{"a":"task-management-system"}`,
		`{"` + ghu + `":1,"` + skAnt + `":2}`,
		`{"o":{"k-` + secret + `":[1]}}`,
	} {
		for name, v := range sets {
			t.Run(name+" "+in, func(t *testing.T) {
				checkSame(t, v, []byte(in))
			})
		}
	}
}

func TestValuesMaskTokensWithoutValues(t *testing.T) {
	for name, v := range map[string]*Values{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			checkMask(t, v, mk(t, skAnt, "t", "k"), string(mk(t, Mask, "t", "k")))
		})
	}
}

func TestValuesMaskFields(t *testing.T) {
	keep := func(key string) bool {
		return key == "id" || strings.HasSuffix(key, "Id") || strings.HasSuffix(key, "Ids")
	}
	in := `{"id":"` + secret + `","optionIds":["` + secret + `","` + ghu + `"],"text":"` + secret +
		`","o":{"id":"` + ghu + `","label":"` + ghu + `"}}`
	want := `{"id":"` + secret + `","optionIds":["` + secret + `","` + ghu + `"],"text":"[redacted]",` +
		`"o":{"id":"` + ghu + `","label":"[redacted]"}}`
	v := set(secret)
	if out := v.MaskFields([]byte(in), keep); string(out) != want {
		t.Errorf("MaskFields\n got %s\nwant %s", out, want)
	}
	// Objects in an array under a kept key follow their own keys.
	in = `{"itemIds":[{"label":"` + secret + `","refId":"` + secret + `"}],"x":["` + secret + `"]}`
	want = `{"itemIds":[{"label":"[redacted]","refId":"` + secret + `"}],"x":["[redacted]"]}`
	if out := v.MaskFields([]byte(in), keep); string(out) != want {
		t.Errorf("MaskFields\n got %s\nwant %s", out, want)
	}
	// A nil keep keeps nothing.
	if out := v.MaskFields([]byte(`{"id":"`+secret+`"}`), nil); string(out) != `{"id":"[redacted]"}` {
		t.Errorf("MaskFields(nil keep) = %s", out)
	}
}

func TestValuesMaskTrailingBackslash(t *testing.T) {
	const val = `abcdefghij\`
	v := set(val)
	for _, text := range []string{val, "x " + val, `"` + val} {
		in := marshal(t, map[string]string{"raw": string(marshal(t, map[string]string{"k": text}))})
		out := v.Mask(in)
		if !json.Valid(out) {
			t.Fatalf("Mask(%s) = %s, not valid JSON", in, out)
		}
		var outer map[string]string
		if err := json.Unmarshal(out, &outer); err != nil {
			t.Fatal(err)
		}
		var got map[string]string
		if err := json.Unmarshal([]byte(outer["raw"]), &got); err != nil {
			t.Fatalf("inner %s: %v", outer["raw"], err)
		}
		if want := strings.ReplaceAll(text, val, Mask); got["k"] != want {
			t.Errorf("inner k = %q, want %q", got["k"], want)
		}
	}
}

func BenchmarkMaskNoHit(b *testing.B) {
	v := set("first-secret-value", "second.secret.value", "third/secret+value=", "fourth_secret_value", special)
	payload := []byte(lorem(16 << 10))
	if out := v.Mask(payload); &out[0] != &payload[0] {
		b.Fatal("payload masked")
	}
	b.ReportAllocs()
	for b.Loop() {
		v.Mask(payload)
	}
}

// lorem is a JSON payload of about n bytes without a secret.
func lorem(n int) string {
	var sb strings.Builder
	sb.WriteString(`{"lines":[`)
	for i := 0; sb.Len() < n; i++ {
		if i > 0 {
			sb.WriteByte(',')
		}
		fmt.Fprintf(&sb, `{"n":%d,"text":"lorem ipsum dolor sit amet, consectetur adipiscing elit %d"}`, i, i)
	}
	sb.WriteString(`]}`)
	return sb.String()
}

func TestValuesConcurrent(t *testing.T) {
	v := &Values{}
	var wg sync.WaitGroup
	for g := range 8 {
		wg.Go(func() {
			for i := range 50 {
				val := fmt.Sprintf("secret-%d-%d-long", g, i)
				v.Add([]byte(val))
				in := mk(t, val, "t", "k")
				if out := v.Mask(in); string(out) != string(mk(t, Mask, "t", "k")) {
					t.Errorf("Mask(%s) = %s", in, out)
				}
				st := v.Stream()
				if out := st.Write("a " + val + " b"); strings.Contains(out, val) {
					t.Errorf("Stream leaked %s", val)
				}
			}
		})
	}
	wg.Wait()
}

// pemKey is a fresh PEM private key block and its base64 body lines.
func pemKey(t testing.TB) (string, []string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	return b.String(), lines[1 : len(lines)-1]
}

func TestValuesPEM(t *testing.T) {
	key, body := pemKey(t)
	v := set(key)
	checkSame(t, v, []byte(`{"a":"-----BEGIN PRIVATE KEY-----"}`))
	checkMask(t, v, []byte(`{"a":"x `+body[1]+` y"}`), `{"a":"x [redacted] y"}`)

	lines := strings.Split(strings.TrimSpace(key), "\n")
	numbered, want := make([]string, len(lines)), make([]string, len(lines))
	for i, l := range lines {
		numbered[i] = fmt.Sprintf("%d\t%s", i+1, l)
		want[i] = numbered[i]
		if i > 0 && i < len(lines)-1 {
			want[i] = fmt.Sprintf("%d\t%s", i+1, Mask)
		}
	}
	checkMask(t, v, marshal(t, map[string]string{"out": strings.Join(numbered, "\n")}),
		string(marshal(t, map[string]string{"out": strings.Join(want, "\n")})))
}

func TestValuesServiceAccount(t *testing.T) {
	key, body := pemKey(t)
	const id = "3f2a9c1b7e4d5a6b8c9d0e1f2a3b4c5d6e7f8091"
	const email = "flow-bot@flow-demo-project.iam.gserviceaccount.com"
	const uri = "https://oauth2.googleapis.com/token"
	doc, err := json.MarshalIndent(struct {
		Type         string `json:"type"`
		ProjectID    string `json:"project_id"`
		PrivateKeyID string `json:"private_key_id"`
		PrivateKey   string `json:"private_key"`
		ClientEmail  string `json:"client_email"`
		TokenURI     string `json:"token_uri"`
	}{"service_account", "flow-demo-project", id, key, email, uri}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	v := set(string(doc))
	// The PEM sits in one JSON line with \n escapes: not split, so a body line alone stays.
	for _, s := range []string{`"type": "service_account",`, uri, email, id, body[1]} {
		checkSame(t, v, marshal(t, map[string]string{"a": s}))
	}
	checkMask(t, v, marshal(t, map[string]string{"a": "cat sa.json\n" + string(doc) + "\n"}),
		string(marshal(t, map[string]string{"a": "cat sa.json\n" + Mask + "\n"})))
}

func TestValuesEnv(t *testing.T) {
	const env = "DB_USER=admin\nDB_PASS=Xy7kd93Lq2\nDB_HOST=db.example.com:5432\nMODE=production-eu\n"
	v := set(env)
	for _, s := range []string{"2\tDB_PASS=Xy7kd93Lq2", "admin", "db.example.com:5432", "production-eu"} {
		checkSame(t, v, marshal(t, map[string]string{"a": s}))
	}
	checkMask(t, v, marshal(t, map[string]string{"a": env}), string(marshal(t, map[string]string{"a": Mask + "\n"})))
}

func TestValuesPartCap(t *testing.T) {
	lines := make([]string, 1000)
	for i := range lines {
		lines[i] = fmt.Sprintf("AbCd%060d", i+1)
	}
	whole := strings.Join(lines, "\n")
	v := set(whole)
	checkMask(t, v, []byte(`{"a":"`+lines[0]+`"}`), `{"a":"[redacted]"}`)
	checkSame(t, v, []byte(`{"a":"`+lines[899]+`"}`))
	checkMask(t, v, marshal(t, map[string]string{"a": whole}), `{"a":"[redacted]"}`)
}

func TestValuesEscapedSlash(t *testing.T) {
	checkMask(t, set("abc/def/ghi123"), []byte(`{"a":"x abc\/def\/ghi123 y"}`), `{"a":"x [redacted] y"}`)
}

func BenchmarkMaskNoHitLarge(b *testing.B) {
	raw := make([]byte, 48)
	lines := make([]string, 1000)
	for i := range lines {
		_, _ = rand.Read(raw)
		lines[i] = base64.StdEncoding.EncodeToString(raw)
	}
	v := set(strings.Join(lines, "\n"))
	payload := []byte(lorem(16 << 10))
	if out := v.Mask(payload); &out[0] != &payload[0] {
		b.Fatal("payload masked")
	}
	b.ReportAllocs()
	for b.Loop() {
		v.Mask(payload)
	}
}

// feed writes pieces into a fresh stream over v, then " trailing text.", and returns all it released.
func feed(t *testing.T, v *Values, pieces []string) string {
	t.Helper()
	st := v.Stream()
	var out strings.Builder
	for _, p := range pieces {
		out.WriteString(st.Write(p))
		if len(st.pending) > MaxHold {
			t.Fatalf("held %d bytes", len(st.pending))
		}
	}
	out.WriteString(st.Write(" trailing text."))
	if st.pending != "" {
		t.Fatalf("still held %q", st.pending)
	}
	return out.String()
}

func TestStreamSecret(t *testing.T) {
	const before = "Sure, here is the task-list for the ghost flow_control skip step: "
	const after = " and that is all.\nNext line follows"
	rng := mrand.New(mrand.NewPCG(1, 2))
	for _, sec := range []string{sk106, known40} {
		v := set(known40, secret)
		text := before + sec + after
		want := maskText(v.load().entries(), text+" trailing text.")
		if strings.Count(want, Mask) != 1 {
			t.Fatalf("masked whole text %q", want)
		}
		check := func(name string, pieces []string) {
			t.Helper()
			got := feed(t, v, pieces)
			if got != want || strings.Contains(got, sec) {
				t.Fatalf("%s: got %q, want %q", name, got, want)
			}
		}
		check("whole", []string{text})
		check("bytes", strings.Split(text, ""))
		for round := range 200 {
			var pieces []string
			for rest := text; rest != ""; {
				n := min(len(rest), 1+rng.IntN(30))
				pieces, rest = append(pieces, rest[:n]), rest[n:]
			}
			check(fmt.Sprintf("round %d", round), pieces)
		}
	}
}

func TestStreamProse(t *testing.T) {
	const text = "We keep a task-list of every ghost in the flow_control loop, then skip ahead.\nDone with that part. "
	pieces := strings.SplitAfter(text, " ")
	pieces = pieces[:len(pieces)-1] // the empty piece after the last space
	for name, v := range map[string]*Values{"nil": nil, "filled": set(known40, secret)} {
		t.Run(name, func(t *testing.T) {
			st := v.Stream()
			var out strings.Builder
			for _, p := range pieces {
				out.WriteString(st.Write(p))
				if st.pending != "" {
					t.Fatalf("after %q held %q", p, st.pending)
				}
			}
			if out.String() != text {
				t.Errorf("got %q", out.String())
			}
		})
	}
}

func TestStreamMaxHold(t *testing.T) {
	st := (*Values)(nil).Stream()
	for range 2000 {
		st.Write("a")
		if len(st.pending) > MaxHold {
			t.Fatalf("held %d bytes", len(st.pending))
		}
	}
	st = (*Values)(nil).Stream()
	st.Write("sk-")
	for range 2000 {
		st.Write("-")
		if len(st.pending) > MaxHold {
			t.Fatalf("held %d bytes", len(st.pending))
		}
	}
}

func TestStreamNilValues(t *testing.T) {
	got := feed(t, nil, strings.Split("key "+sk106+" end", ""))
	if want := "key [redacted] end trailing text."; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestStreamValueAddedLater(t *testing.T) {
	v := &Values{}
	st := v.Stream()
	out := st.Write("first part ")
	v.Add([]byte(known40))
	for _, p := range strings.Split("then "+known40+" end.", "") {
		out += st.Write(p)
	}
	if want := "first part then [redacted] end."; out != want {
		t.Errorf("got %q, want %q", out, want)
	}
}

func BenchmarkStreamWrite(b *testing.B) {
	v := set("first-secret-value", "second.secret.value", "third/secret+value=", "fourth_secret_value", known40)
	var sb strings.Builder
	for sb.Len() < 4<<10 {
		sb.WriteString("The quick brown fox jumps over the lazy dog, then checks the task-list and skips ahead. ")
	}
	text := sb.String()
	var pieces []string
	for i := 0; i < len(text); i += 20 {
		pieces = append(pieces, text[i:min(i+20, len(text))])
	}
	b.ReportAllocs()
	for b.Loop() {
		st := v.Stream()
		for _, p := range pieces {
			st.Write(p)
		}
	}
}
