// Package lang provides language codes used across the project.
package lang

// Code is a language code (ISO 639-1, ISO 639-3, or BCP 47).
type Code string

// Languages used by the project and supported by Qwen-MT.
const (
	Auto Code = "auto"

	EN Code = "en" // English
	ZH Code = "zh" // Chinese
	RU Code = "ru" // Russian
	JA Code = "ja" // Japanese
	KO Code = "ko" // Korean
	ES Code = "es" // Spanish
	FR Code = "fr" // French
	PT Code = "pt" // Portuguese
	DE Code = "de" // German
	IT Code = "it" // Italian
	TH Code = "th" // Thai
	VI Code = "vi" // Vietnamese
	ID Code = "id" // Indonesian
	MS Code = "ms" // Malay
	AR Code = "ar" // Arabic
	HI Code = "hi" // Hindi
	HE Code = "he" // Hebrew
	MY Code = "my" // Burmese
	TA Code = "ta" // Tamil
	UR Code = "ur" // Urdu
	BN Code = "bn" // Bengali
	PL Code = "pl" // Polish
	NL Code = "nl" // Dutch
	RO Code = "ro" // Romanian
	TR Code = "tr" // Turkish
	KM Code = "km" // Khmer
	LO Code = "lo" // Lao
	CS Code = "cs" // Czech
	EL Code = "el" // Greek
	SV Code = "sv" // Swedish
	HU Code = "hu" // Hungarian
	DA Code = "da" // Danish
	FI Code = "fi" // Finnish
	UK Code = "uk" // Ukrainian
	BG Code = "bg" // Bulgarian
	SR Code = "sr" // Serbian
	TE Code = "te" // Telugu
	AF Code = "af" // Afrikaans
	HY Code = "hy" // Armenian
	AS Code = "as" // Assamese
	EU Code = "eu" // Basque
	BE Code = "be" // Belarusian
	BS Code = "bs" // Bosnian
	CA Code = "ca" // Catalan
	HR Code = "hr" // Croatian
	ET Code = "et" // Estonian
	GL Code = "gl" // Galician
	KA Code = "ka" // Georgian
	GU Code = "gu" // Gujarati
	IS Code = "is" // Icelandic
	JV Code = "jv" // Javanese
	KN Code = "kn" // Kannada
	KK Code = "kk" // Kazakh
	LV Code = "lv" // Latvian
	LT Code = "lt" // Lithuanian
	LB Code = "lb" // Luxembourgish
	MK Code = "mk" // Macedonian
	MT Code = "mt" // Maltese
	MR Code = "mr" // Marathi
	NE Code = "ne" // Nepali
	AZ Code = "az" // North Azerbaijani
	NB Code = "nb" // Norwegian Bokmal
	NN Code = "nn" // Norwegian Nynorsk
	OC Code = "oc" // Occitan
	OR Code = "or" // Odia
	SD Code = "sd" // Sindhi
	SI Code = "si" // Sinhala
	SK Code = "sk" // Slovak
	SL Code = "sl" // Slovenian
	SW Code = "sw" // Swahili
	TL Code = "tl" // Tagalog
	SQ Code = "sq" // Tosk Albanian
	CY Code = "cy" // Welsh
	FA Code = "fa" // Western Persian

	// Extended codes
	ZH_TW Code = "zh_tw" // Traditional Chinese
	YUE   Code = "yue"   // Cantonese
	AST   Code = "ast"   // Asturian
	CEB   Code = "ceb"   // Cebuano
	ARZ   Code = "arz"   // Egyptian Arabic
	MAI   Code = "mai"   // Maithili
	ACM   Code = "acm"   // Mesopotamian Arabic
	ARY   Code = "ary"   // Moroccan Arabic
	ARS   Code = "ars"   // Najdi Arabic
	APC   Code = "apc"   // North Levantine Arabic
	UZ    Code = "uz"    // Northern Uzbek
	PAG   Code = "pag"   // Pangasinan
	SCN   Code = "scn"   // Sicilian
	AJP   Code = "ajp"   // South Levantine Arabic
	ACQ   Code = "acq"   // Ta'izzi-Adeni Arabic
	AEB   Code = "aeb"   // Tunisian Arabic
	VEC   Code = "vec"   // Venetian
	WAR   Code = "war"   // Waray
)

var names = map[Code]string{
	EN: "English", ZH: "Chinese", ZH_TW: "Traditional Chinese",
	RU: "Russian", JA: "Japanese", KO: "Korean",
	ES: "Spanish", FR: "French", PT: "Portuguese",
	DE: "German", IT: "Italian", TH: "Thai",
	VI: "Vietnamese", ID: "Indonesian", MS: "Malay",
	AR: "Arabic", HI: "Hindi", HE: "Hebrew",
	MY: "Burmese", TA: "Tamil", UR: "Urdu",
	BN: "Bengali", PL: "Polish", NL: "Dutch",
	RO: "Romanian", TR: "Turkish", KM: "Khmer",
	LO: "Lao", YUE: "Cantonese", CS: "Czech",
	EL: "Greek", SV: "Swedish", HU: "Hungarian",
	DA: "Danish", FI: "Finnish", UK: "Ukrainian",
	BG: "Bulgarian", SR: "Serbian", TE: "Telugu",
	AF: "Afrikaans", HY: "Armenian", AS: "Assamese",
	AST: "Asturian", EU: "Basque", BE: "Belarusian",
	BS: "Bosnian", CA: "Catalan", CEB: "Cebuano",
	HR: "Croatian", ARZ: "Egyptian Arabic", ET: "Estonian",
	GL: "Galician", KA: "Georgian", GU: "Gujarati",
	IS: "Icelandic", JV: "Javanese", KN: "Kannada",
	KK: "Kazakh", LV: "Latvian", LT: "Lithuanian",
	LB: "Luxembourgish", MK: "Macedonian", MAI: "Maithili",
	MT: "Maltese", MR: "Marathi", ACM: "Mesopotamian Arabic",
	ARY: "Moroccan Arabic", ARS: "Najdi Arabic", NE: "Nepali",
	AZ: "North Azerbaijani", APC: "North Levantine Arabic",
	UZ: "Northern Uzbek", NB: "Norwegian Bokmal",
	NN: "Norwegian Nynorsk", OC: "Occitan", OR: "Odia",
	PAG: "Pangasinan", SCN: "Sicilian", SD: "Sindhi",
	SI: "Sinhala", SK: "Slovak", SL: "Slovenian",
	AJP: "South Levantine Arabic", SW: "Swahili", TL: "Tagalog",
	ACQ: "Ta'izzi-Adeni Arabic", SQ: "Tosk Albanian",
	AEB: "Tunisian Arabic", VEC: "Venetian", WAR: "Waray",
	CY: "Welsh", FA: "Western Persian",
}

// Name returns the English name for a language code.
// Returns the code itself if unknown.
func Name(c Code) string {
	if n, ok := names[c]; ok {
		return n
	}
	return string(c)
}
