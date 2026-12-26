package runtime

import "strings"

// CountryCodeVar is the switch variable with the country code of the site. The
// installer writes 1, or the code of the country set in the default settings.
const CountryCodeVar = "default_countrycode"

// CountryCode is the country whose national numbers the site dials: 1 (North
// America) unless the switch's variables name another.
func CountryCode(value string) string {
	value = strings.TrimPrefix(strings.TrimSpace(value), "+")
	if !isDigitString(value) || value[0] == '0' || value[0] == '1' { // 1242 is North America too
		return "1"
	}
	return value
}

// normalizeNumber gives an outside number its country code, as VoiceML's
// <Number> expects it: VoiceML itself takes ten digits for a North American
// number. Short codes and extensions pass through unchanged.
func (v *Vars) normalizeNumber(n string) string {
	n = strings.TrimSpace(n)
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, n)
	if digits == "" {
		return n
	}
	if strings.HasPrefix(n, "+") {
		return "+" + digits
	}
	if country := CountryCode(v.variable(CountryCodeVar, 0)); country != "1" {
		return internationalNumber(digits, country, v.variable("default_exitcode", 0))
	}
	switch {
	case len(digits) == 10 && digits[0] >= '2':
		return "+1" + digits
	case len(digits) == 11 && digits[0] == '1':
		return "+" + digits
	case strings.HasPrefix(digits, "011") && len(digits) > 7:
		return "+" + digits[3:]
	}
	return digits
}

// nationalDigits is how long the national numbers of a country get that can
// begin with the country's own code. Elsewhere a number that begins with the
// code has it.
var nationalDigits = map[string]int{"7": 10, "52": 10, "55": 11, "86": 11, "91": 10}

// internationalNumber reads the digits dialed at a site outside North America:
// after the exit code, with the country code, or a national number with or
// without its 0. More than ten digits that are none of these are a number of
// another country without its "+".
func internationalNumber(digits, country, exit string) string {
	if len(digits) < 7 {
		return digits
	}
	// 011 is the installer's value, and the beginning of numbers in Leeds.
	if exit = strings.TrimSpace(exit); exit != "" && exit != "011" && isDigitString(exit) && strings.HasPrefix(digits, exit) {
		return "+" + digits[len(exit):]
	}
	national := max(10, nationalDigits[country])
	switch {
	case strings.HasPrefix(digits, "00"):
		return "+" + digits[2:]
	case digits[0] == '0' && country == "39": // Italy's numbers keep the 0
		return "+" + country + digits
	case digits[0] == '0':
		return "+" + country + digits[1:]
	case country == "7" && len(digits) == 11 && digits[0] == '8': // Russia dials 8 where others dial 0
		return "+7" + digits[1:]
	case strings.HasPrefix(digits, country) && len(digits) >= len(country)+7 && len(digits) > nationalDigits[country],
		len(digits) > national:
		return "+" + digits
	}
	return "+" + country + digits
}
