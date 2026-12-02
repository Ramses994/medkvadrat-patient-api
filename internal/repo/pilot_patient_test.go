package repo

import "testing"

func TestParsePilotQuery_PhoneNormalized(t *testing.T) {
	const want = "79265906994"
	cases := []struct {
		raw   string
		ok    bool
		phone string
	}{
		{raw: "9265906994", ok: true, phone: want},
		{raw: "8 926 590 69 94", ok: true, phone: want},
		{raw: "+7 (926) 590-69-94", ok: true, phone: want},
		{raw: "+4712345678", ok: false},
		{raw: "12345", ok: true, phone: ""},
	}
	for _, tc := range cases {
		id, phone, ok := ParsePilotQuery(tc.raw)
		if ok != tc.ok {
			t.Fatalf("%q ok=%v want %v", tc.raw, ok, tc.ok)
		}
		if !tc.ok {
			continue
		}
		if tc.phone != "" {
			if id != 0 || phone != tc.phone {
				t.Fatalf("%q id=%d phone=%q", tc.raw, id, phone)
			}
			continue
		}
		if id != 12345 || phone != "" {
			t.Fatalf("%q id=%d phone=%q", tc.raw, id, phone)
		}
	}
}