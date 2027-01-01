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
	"testing"
)

// flowTok has the shape of a Flow API token: flow_ and 52 lowercase base32 characters.
var flowTok = "flow_" + strings.Repeat("a2b3c4d5", 6) + "z7q2"

// Invented values of the other shapes, built from parts.
var (
	sigTok   = "flowsig_" + strings.Repeat("a2b3c4d5", 6) + "z7q2"
	jwtTok   = "eyJ" + "hbGciOiJub25lIn0" + ".eyJ" + "zdWIiOiJkdW1teSJ9" + ".ZHVtbXk"
	basicTok = base64.StdEncoding.EncodeToString([]byte("dummy:pass-word"))
)

func TestString(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"bearer", "Authorization: Bearer abc.DEF-123_x/y+z==", "Authorization: [redacted]"},
		{"userinfo", "clone https://x-access-token:s3cr3t@github.com/o/r.git failed",
			"clone https://[redacted]@github.com/o/r.git failed"},
		{"ghp", "token ghp_AbC123xyz end", "token [redacted] end"},
		{"ghu", "token " + ghu + " end", "token [redacted] end"},
		{"github_pat", "token " + pat + " end", "token [redacted] end"},
		// Shorter than an sk- key: only its prefix tells it is a token.
		{"short sk-ant", "token sk-ant-abc end", "token [redacted] end"},
		{"sk- key", "key " + skProj + " end", "key [redacted] end"},
		{"sk- word", "the sk-x flag", "the sk-x flag"},
		{"flow", "token " + flowTok + ", next", "token [redacted], next"},
		{"flow identifier", "counter flow_restart, prefix __Host-flow_", "counter flow_restart, prefix __Host-flow_"},
		{"prefix inside a word", "xghp_abc", "xghp_abc"},
		{"flowsig", "hook " + sigTok + ", next", "hook [redacted], next"},
		{"flowsig identifier", "flowsig_wrong, flowsig_", "flowsig_wrong, flowsig_"},
		{"jwt", "t=" + jwtTok + " end", "t=[redacted] end"},
		{"no jwt", "eyJfile.go and app.3f2a.js", "eyJfile.go and app.3f2a.js"},

		{"escape then ghp", `{"out":"x\nghp_AbC123xyz\n"}`, `{"out":"x\n[redacted]\n"}`},
		{"escape then bearer", `"x\tBearer abc.DEF"`, `"x\t[redacted]"`},
		{"escape then sk", `"x\r` + skProj + `"`, `"x\r[redacted]"`},
		{"escape then flow", `"x\n` + flowTok + `\n"`, `"x\n[redacted]\n"`},
		{"escape then jwt", `"x\n` + jwtTok + `"`, `"x\n[redacted]"`},
		{"html escape then ghp", `"x\u003cghp_AbC123xyz"`, `"x\u003c[redacted]"`},
		{"escape then words", `"x\nnghp_abc\ngit sha\nflow_restart"`, `"x\nnghp_abc\ngit sha\nflow_restart"`},

		{"userinfo without colon", "clone https://Ab3dE5gH7j@host.example/o/r.git", "clone https://[redacted]@host.example/o/r.git"},
		{"password with @", "clone https://u:pa@ssword99@host.example/o", "clone https://[redacted]@host.example/o"},
		{"urls without credentials", `https://host.example/@scope/x?m=a@b ssh://git@host.example/o/r ["https://host.example","a@b"]`,
			`https://host.example/@scope/x?m=a@b ssh://git@host.example/o/r ["https://host.example","a@b"]`},

		{"basic header", "Authorization: Basic " + basicTok + " end", "Authorization: [redacted] end"},
		{"basic header, no user:password", "authorization: basic Ab3dE5gH", "authorization: [redacted]"},
		{"basic header json", `{\"Authorization\":\"Basic ` + basicTok + `\"}`, `{\"Authorization\":\"[redacted]\"}`},
		{"basic value alone", "Basic " + basicTok, "[redacted]"},
		{"escape then basic", `"x\nBasic ` + basicTok + `"`, `"x\n[redacted]"`},
		{"basic words", `basic authentication, a Basic information page, WWW-Authenticate: Basic realm="x"`,
			`basic authentication, a Basic information page, WWW-Authenticate: Basic realm="x"`},

		{"api key", "X-Api-Key: Ab3dE5gH7j, next", "X-Api-Key: [redacted], next"},
		{"api key json", `{"x-api-key":"Ab3d:E5|gH7j","n":1}`, `{"x-api-key":"[redacted]","n":1}`},
		{"api key json header", `{"X-Api-Key":["Ab3dE5gH7j"]}`, `{"X-Api-Key":["[redacted]"]}`},
		{"api key go header", "map[Accept:[a] X-Api-Key:[Ab3dE5gH7j]]", "map[Accept:[a] X-Api-Key:[redacted]]"},
		{"api key of a known shape", "X-Api-Key: " + skProj, "X-Api-Key: [redacted]"},
		{"api key quoted, separators in it", `X-Api-Key: "a,b;cdefgh" end`, `X-Api-Key: "[redacted]" end`},
		{"api key quoted, blanks and a quote in it", `{"x-api-key":"a] b\"c}d","n":1}`, `{"x-api-key":"[redacted]","n":1}`},
		{"api key single-quoted", `{'X-Api-Key': 'a,"b<c', 'n': 1}`, `{'X-Api-Key': '[redacted]', 'n': 1}`},
		{"api key json twice, separators in it", `"{\"x-api-key\":\"a,b}c\",\"n\":1}"`, `"{\"x-api-key\":\"[redacted]\",\"n\":1}"`},
		{"api key quote never closed", `X-Api-Key: "a,b;cdefgh`, `X-Api-Key: "[redacted]`},
		{"api key unquoted, separators in it", "x-api-key: abc{def}ghi12345\nnext", "x-api-key: [redacted]\nnext"},
		{"api key in a quoted header", `curl -H "X-Api-Key: a,b;{c}d" -v`, `curl -H "X-Api-Key: [redacted]" -v`},
		{"api key unquoted in braces", "{x-api-key: a,b}, next", "{x-api-key: [redacted]}, next"},
		{"api key go header, separators in it", "map[X-Api-Key:[a]b,c] Accept:[a]]", "map[X-Api-Key:[redacted] Accept:[a]]"},
		{"api key behind a mask", "x-api-key: [redacted]{def}ghi", "x-api-key: [redacted]"},
		{"api key names only", `["X-Api-Key:","Accept:"] grep "X-Api-Key:" a "b"`, `["X-Api-Key:","Accept:"] grep "X-Api-Key:" a "b"`},
		{"no api key", `X-Api-Key header missing; "X-Api-Key":"" X-Api-Key:\nnext`, `X-Api-Key header missing; "X-Api-Key":"" X-Api-Key:\nnext`},

		{"ids", "commit 7494c06ab17494c06ab17494c06ab17494c06ab1 session 0190f3c2-7b1e-7c3a-9d2e-5f6a7b8c9d0e id=msg_01Ab3dE5gH7j",
			"commit 7494c06ab17494c06ab17494c06ab17494c06ab1 session 0190f3c2-7b1e-7c3a-9d2e-5f6a7b8c9d0e id=msg_01Ab3dE5gH7j"},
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
	pat    = "github_pat_" + strings.Repeat("Ab3dE5gH7j", 8) + "_x"
	skAnt  = "sk-ant-api03-" + strings.Repeat("Ab3dE5gH7j", 9) + "K9m-_"
	skProj = "sk-proj-" + strings.Repeat("Ab3dE5gH7j", 4) + "K9m2Np7Q"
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

func TestValuesMask(t *testing.T) {
	v := set("nine-byte", "  "+secret+"\n", special, "abc/def/ghi123")
	for _, c := range []struct {
		name     string
		in, want []byte
	}{
		{"short ignored", []byte(`{"a":"x nine-byte y"}`), []byte(`{"a":"x nine-byte y"}`)},
		{"string field", mk(t, "pre "+secret+" post", "t", "k"), mk(t, "pre [redacted] post", "t", "k")},
		{"nested field", mk(t, "n", secret, "k"), mk(t, "n", Mask, "k")},
		{"object key stays", mk(t, "n", "t", "k-"+secret), mk(t, "n", "t", "k-"+secret)},
		{"special", mk(t, "a "+special+" b", "t", "k"), mk(t, "a [redacted] b", "t", "k")},
		{"double encoded", mk(t, inner(t, "x "+special+" y"), "t", "k"), mk(t, inner(t, "x [redacted] y"), "t", "k")},
		{"escaped slash", []byte(`{"a":"x abc\/def\/ghi123 y"}`), []byte(`{"a":"x [redacted] y"}`)},
		{"verbatim outside",
			[]byte(`{"z": 1.50, "a":[1e3 , true,null], "s":"has ` + secret + `", "h":"` + "\\u003c" + `ok\/"}`),
			[]byte(`{"z": 1.50, "a":[1e3 , true,null], "s":"has [redacted]", "h":"` + "\\u003c" + `ok\/"}`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			checkMask(t, v, c.in, string(c.want))
		})
	}
}

// Token shapes are masked with or without known values, also inside a double-encoded payload.
func TestValuesMaskTokens(t *testing.T) {
	checkSame(t, nil, []byte(`{"a":"flowsig_wrong"}`))
	for _, tok := range []string{ghp, ghu, pat, skAnt, skProj, flowTok, sigTok} {
		for _, c := range []struct{ name, in, want string }{
			{"spaced", `{"a":"key ` + tok + ` end"}`, `{"a":"key [redacted] end"}`},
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

func TestValuesMaskFields(t *testing.T) {
	keep := func(key string) bool {
		return key == "id" || strings.HasSuffix(key, "Id") || strings.HasSuffix(key, "Ids")
	}
	in := `{"id":"` + secret + `","optionIds":["` + secret + `","` + ghu + `"],"text":"` + secret +
		`","o":{"id":"` + ghu + `","label":"` + ghu + `"}}`
	want := `{"id":"` + secret + `","optionIds":["` + secret + `","` + ghu + `"],"text":"[redacted]",` +
		`"o":{"id":"` + ghu + `","label":"[redacted]"}}`
	if out := set(secret).MaskFields([]byte(in), keep); string(out) != want {
		t.Errorf("MaskFields\n got %s\nwant %s", out, want)
	}

	// Below a free key nothing is kept, at any depth; behind it ids are kept again.
	in = `{"id":"` + secret + `","input":{"id":"` + secret + `","l":[{"keyIds":["` + ghu + `"]}],"taskId":"task-17"},` +
		`"toolId":"` + secret + `","questions":[{"id":"` + secret + `"}]}`
	want = `{"id":"` + secret + `","input":{"id":"[redacted]","l":[{"keyIds":["[redacted]"]}],"taskId":"task-17"},` +
		`"toolId":"` + secret + `","questions":[{"id":"` + secret + `"}]}`
	if out := set(secret).MaskFields([]byte(in), keep, "input"); string(out) != want {
		t.Errorf("MaskFields with a free key\n got %s\nwant %s", out, want)
	}
}

// A value ending in a backslash, masked inside a double-encoded payload, leaves the inner JSON valid.
func TestValuesMaskTrailingBackslash(t *testing.T) {
	const val = `abcdefghij\`
	v := set(val)
	for _, text := range []string{val, "x " + val, `"` + val} {
		in := marshal(t, map[string]string{"raw": string(marshal(t, map[string]string{"k": text}))})
		out := v.Mask(in)
		var outer map[string]string
		if err := json.Unmarshal(out, &outer); err != nil {
			t.Fatalf("Mask(%s) = %s: %v", in, out, err)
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

// A PEM key is masked line by line, its armor stays.
func TestValuesPEM(t *testing.T) {
	key, body := pemKey(t)
	v := set(key)
	checkSame(t, v, []byte(`{"a":"-----BEGIN PRIVATE KEY-----"}`))
	checkMask(t, v, []byte(`{"a":"x `+body[1]+` y"}`), `{"a":"x [redacted] y"}`)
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

// A secret split across stream writes at any point is masked, and the stream holds at most MaxHold bytes.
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
		for round := range 50 {
			var pieces []string
			for rest := text; rest != ""; {
				n := min(len(rest), 1+rng.IntN(30))
				pieces, rest = append(pieces, rest[:n]), rest[n:]
			}
			check(fmt.Sprintf("round %d", round), pieces)
		}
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
