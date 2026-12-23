package content

// SMS encoding (types.go, SMSInfo): shown to the marketer, never enforced.
// The limit stays 160 code points (D9).

// gsmBasic is the GSM 03.38 default alphabet (the escape code point is
// left out). Each character is one septet.
const gsmBasic = "@£$¥èéùìòÇ\nØø\rÅå" +
	"Δ_ΦΓΛΩΠΨΣΘΞÆæßÉ" +
	" !\"#¤%&'()*+,-./0123456789:;<=>?" +
	"¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§" +
	"¿abcdefghijklmnopqrstuvwxyzäöñüà"

// gsmExtension is the extension table: each character is an escape plus a
// code, two septets.
const gsmExtension = "\f^{}\\[~]|€"

var gsmBasicSet, gsmExtensionSet = runeSet(gsmBasic), runeSet(gsmExtension)

func runeSet(s string) map[rune]bool {
	m := make(map[rune]bool, len(s))
	for _, r := range s {
		m[r] = true
	}
	return m
}

func inGSM(r rune) bool { return gsmBasicSet[r] || gsmExtensionSet[r] }

// unitsOf counts s in the encoding's units: septets for GSM-7 (extension
// characters count 2), UTF-16 code units for UCS-2 (a character outside the
// BMP, such as an emoji, counts 2).
func unitsOf(s string, enc Encoding) int {
	n := 0
	for _, r := range s {
		switch {
		case enc == UCS2 && r > 0xFFFF:
			n += 2
		case enc == GSM7 && gsmExtensionSet[r]:
			n += 2
		default:
			n++
		}
	}
	return n
}

// smsParts is the number of SMS parts for units in enc: one part up to
// 160 (GSM-7) or 70 (UCS-2) units, otherwise 153 or 67 per part, because
// each part of a concatenated message gives 7 septets (3 UCS-2 units) to
// the header. An empty SMS has 0 parts.
func smsParts(units int, enc Encoding) int {
	single, multi := 160, 153
	if enc == UCS2 {
		single, multi = 70, 67
	}
	switch {
	case units <= 0:
		return 0
	case units <= single:
		return 1
	default:
		return (units + multi - 1) / multi
	}
}

// smsInfo describes the SMS made of parts. Each placeholder counts as
// max(its longest real value, its fallback's units), a real value being one
// unit per character; its fallback and the literal text decide the
// encoding. lengths may be nil.
func smsInfo(parts []part, lengths PlaceholderLengths) SMSInfo {
	nonGSM := []string{} // never nil: it is "non_gsm": [] in JSON
	seen := map[rune]bool{}
	note := func(s string) {
		for _, r := range s {
			if !inGSM(r) && !seen[r] {
				seen[r] = true
				nonGSM = append(nonGSM, string(r))
			}
		}
	}
	for _, p := range parts {
		if p.placeholder {
			note(p.fallback)
		} else {
			note(p.text)
		}
	}
	enc := GSM7
	if len(nonGSM) > 0 {
		enc = UCS2
	}
	units := 0
	for _, p := range parts {
		if !p.placeholder {
			units += unitsOf(p.text, enc)
			continue
		}
		units += max(lengths[p.name], unitsOf(p.fallback, enc))
	}
	return SMSInfo{Encoding: enc, Units: units, Parts: smsParts(units, enc), NonGSM: nonGSM}
}

// RenderedSMSInfo describes an SMS that is already rendered for one
// recipient: plain text, with no placeholders in it, so braces in a name
// are text. The preview uses it for the per-recipient encoding and part
// count.
func RenderedSMSInfo(text string) SMSInfo {
	return smsInfo([]part{{text: text}}, nil)
}
