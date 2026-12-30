package emailgrant

import "slices"

// PublicDomains are mail providers anyone can get an address at, so allowing
// the whole domain would allow anyone. web/src/app/chat/ui/publicMailDomains.ts
// holds the same list (TestPublicDomainsMatchTheWebList).
var PublicDomains = []string{
	"126.com", "163.com", "aol.com", "att.net", "bigpond.com", "bk.ru", "btinternet.com",
	"comcast.net", "cox.net", "daum.net", "duck.com", "email.com", "fastmail.com", "fastmail.fm",
	"foxmail.com", "free.fr", "freenet.de", "gmail.com", "gmx.at", "gmx.ch", "gmx.com", "gmx.de",
	"gmx.fr", "gmx.net", "googlemail.com", "hanmail.net", "hey.com", "hotmail.be", "hotmail.ca",
	"hotmail.co.uk", "hotmail.com", "hotmail.com.br", "hotmail.de", "hotmail.es", "hotmail.fr",
	"hotmail.it", "hotmail.nl", "hushmail.com", "i.ua", "icloud.com", "inbox.com", "inbox.ru",
	"interia.pl", "laposte.net", "libero.it", "list.ru", "live.ca", "live.co.uk", "live.com",
	"live.com.au", "live.de", "live.fr", "live.it", "live.nl", "mac.com", "mail.com", "mail.ru",
	"mailbox.org", "me.com", "msn.com", "naver.com", "o2.pl", "onet.pl", "orange.fr", "outlook.com",
	"outlook.com.br", "outlook.de", "outlook.es", "outlook.fr", "outlook.it", "outlook.jp",
	"passport.com", "pm.me", "posteo.de", "proton.me", "protonmail.ch", "protonmail.com", "qq.com",
	"rediffmail.com", "rocketmail.com", "rogers.com", "sbcglobal.net", "sfr.fr", "shaw.ca",
	"sina.com", "sky.com", "sohu.com", "t-online.de", "tuta.com", "tuta.io", "tutamail.com",
	"tutanota.com", "tutanota.de", "ukr.net", "uol.com.br", "verizon.net", "virgilio.it",
	"virginmedia.com", "wanadoo.fr", "web.de", "wp.pl", "ya.ru", "yahoo.ca", "yahoo.co.in",
	"yahoo.co.jp", "yahoo.co.uk", "yahoo.com", "yahoo.com.au", "yahoo.com.br", "yahoo.com.mx",
	"yahoo.de", "yahoo.es", "yahoo.fr", "yahoo.it", "yandex.com", "yandex.ru", "yeah.net",
	"ymail.com", "zoho.com", "zohomail.com",
}

// PublicDomain reports whether a canonical domain is one of them.
func PublicDomain(domain string) bool {
	_, found := slices.BinarySearch(PublicDomains, domain)
	return found
}
