package emailgrant

import (
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"
)

// Domains anyone can get an address at: allowing the whole domain would allow
// anyone, so only an address there can be allowed. Four kinds of host are here:
//
//   - mail providers: free and paid mailboxes, telecoms with customer mail,
//     privacy and throwaway mail
//   - mailing lists and groups: anyone can start a list and be its address
//   - relays and aliases: addresses that stand in for someone's own, made up
//     by a privacy service or a marketplace
//   - mail-in addresses: apps that give each user an address that files or
//     passes on what is sent to it
//
// testdata/domains.json has examples of each. No such list is complete; the
// card therefore says what a domain means (docs/EMAIL-GRANTS.md).
// web/src/app/chat/ui/publicMailDomains.ts holds the same lists
// (TestPublicDomainsMatchTheWebList).

// PublicMailNames are providers with addresses under many endings
// (yahoo.co.id, outlook.com.br): the name counts, whatever follows it.
var PublicMailNames = []string{
	"aol", "fastmail", "gmail", "gmx", "googlemail", "hotmail", "hushmail", "icloud", "inbox", "live", "mail",
	"msn", "outlook", "proton", "protonmail", "rocketmail", "t-online", "tuta", "tutanota", "windowslive",
	"yahoo", "yandex", "ymail", "zoho", "zohomail",
}

// SharedSecondLevels are the names that, before a country's two letters, make
// an ending people register names under: co.uk, com.br.
var SharedSecondLevels = []string{
	"ac", "co", "com", "edu", "go", "gob", "gouv", "gov", "in", "ne", "net", "or", "org",
}

// PublicDomains are the others, of all four kinds, sorted. One of them also
// stands for the domains under it.
var PublicDomains = []string{
	"012.net.il", "013.net", "10086.cn", "10minutemail.com", "123mail.org", "126.com", "126.net", "12move.nl",
	"139.com", "163.com", "188.com", "189.cn", "1und1.de", "21cn.com", "263.net", "263.net.cn", "33mail.com",
	"3g.ua", "4wrd.cc", "8alias.com", "8shield.net", "9online.fr", "a1.net", "aapt.net.au", "absamail.co.za",
	"abv.bg", "accountant.com", "actcom.co.il", "adam.com.au", "addy.io", "addymail.com", "adinet.com.uy",
	"aim.com", "airmail.cc", "airtelbroadband.in", "airtelmail.com", "airtelmail.in", "aleeas.com",
	"alice-dsl.de", "alice-dsl.net", "alice.it", "aliceadsl.fr", "aliceposta.it", "aliyun.com", "ameritech.net",
	"amorki.pl", "anonaddy.com", "anonaddy.me", "aon.at", "apollo.lv", "arabia.com", "arcor.de", "arnet.com.ar",
	"arrakis.es", "asahi-net.or.jp", "asia.com", "atlas.cz", "att.net", "au.com", "auone.jp", "autistici.org",
	"autograf.pl", "autorambler.ru", "awalnet.net.sa", "ayna.com", "azet.sk", "barak.net.il", "base.be",
	"batelco.com.bh", "bbox.fr", "bdonline.com", "beeline.ru", "belgacom.net", "bell.ca", "bell.net",
	"bellsouth.net", "berlin.com", "bezeqint.net", "biglobe.ne.jp", "bigmir.net", "bigpond.com", "bigpond.net",
	"bigpond.net.au", "bih.net.ba", "bk.ru", "blu.it", "bluemail.ch", "bluewin.ch", "blueyonder.co.uk",
	"boards.trello.com", "bol-online.com", "bol.com.br", "bredband.net", "bredband2.com", "broadpark.no",
	"brturbo.com.br", "brutele.be", "bsnl.co.in", "bsnl.in", "btconnect.com", "btinternet.com",
	"btopenworld.com", "bttb.net.bd", "burnermail.io", "buziaczek.pl", "cable.net.co", "cableone.net",
	"caiway.net", "caiway.nl", "cantv.net", "caramail.com", "caramail.fr", "casema.nl", "cegetel.net",
	"centrum.cz", "centrum.sk", "centurylink.net", "centurytel.net", "charter.net", "cheerful.com", "chello.at",
	"chello.nl", "chollian.net", "citechco.net", "citromail.hu", "ciudad.com.ar", "clear.net.nz",
	"click21.com.br", "clicknet.ro", "clix.pt", "cloudmailin.net", "club-internet.fr", "cock.li", "cogeco.ca",
	"cogeco.net", "comcast.net", "comhem.se", "compuserve.com", "consultant.com", "contractor.net",
	"countermail.com", "cox.net", "criptext.com", "cs.com", "ctemplar.com", "cyberia.net.lb", "cytanet.com.cy",
	"dataone.in", "daum.net", "dbmail.com", "delfi.lt", "demon.co.uk", "dion.ne.jp", "dir.bg", "directbox.com",
	"disney.ne.jp", "dispostable.com", "disroot.org", "djaweb.dz", "dnainternet.net", "docomo.ne.jp",
	"dodo.com.au", "dr.com", "dralias.com", "dreamwiz.com", "drei.at", "du.ae", "duck.com", "e-kolay.net",
	"e1.ru", "e4ward.com", "earthlink.net", "eastlink.ca", "eim.ae", "eir.ie", "eircom.net", "elisanet.fi",
	"email.com", "email.cz", "email.de", "email.it", "email.ua", "emailn.de", "embarqmail.com",
	"emirates.net.ae", "empal.com", "engineer.com", "entel.cl", "entelchile.net", "eonet.ne.jp", "epost.de",
	"erine.email", "etb.net.co", "eth.net", "eunet.rs", "europe.com", "euskalnet.net", "ewe.net", "ewetel.net",
	"excite.co.jp", "excite.com", "execs.com", "eyou.com", "ezweb.ne.jp", "fastwebnet.it", "fibertel.com.ar",
	"filternet.nl", "financier.com", "firemail.de", "flash.net", "forthnet.gr", "forwardemail.net",
	"foxmail.com", "framagroupes.org", "framalistes.org", "free.fr", "freeler.nl", "freelists.org",
	"freemail.gr", "freemail.hu", "freenet.de", "freeserve.co.uk", "frontier.com", "frontiernet.net",
	"fsmail.net", "gaggle.email", "gawab.com", "gazeta.pl", "gbg.bg", "genion.de", "get2net.dk", "getnada.com",
	"giallo.it", "globo.com", "globomail.com", "glocalnet.net", "gnet.tn", "go.com.jo", "go2.pl", "goo.jp",
	"goo.ne.jp", "googlegroups.com", "green.ch", "groups.io", "guerrillamail.com", "guest.booking.com",
	"hanmail.net", "hanmir.com", "hetnet.nl", "hey.com", "hi-ho.ne.jp", "hinet.net", "hispeed.ch", "hkbn.net",
	"hol.gr", "home.nl", "home.ro", "hot.ee", "hotbox.ru", "hughes.net", "hush.com", "i-cable.com",
	"i.softbank.jp", "i.ua", "iafrica.com", "iam.ma", "idm.net.lb", "ig.com.br", "ihug.co.nz", "iinet.net.au",
	"ik.me", "in.gr", "iname.com", "inbound.postmarkapp.com", "inco.com.lb", "indamail.hu", "indiatimes.com",
	"indigo.ie", "inet.fi", "inet.hr", "infinitum.com.mx", "infonie.fr", "infoseek.jp", "inode.at", "int.pl",
	"interfree.it", "interia.com", "interia.eu", "interia.pl", "internet.ru", "internode.on.net",
	"inventati.org", "inwind.it", "iol.ie", "iol.it", "iol.pt", "iprimus.com.au", "ironvest.com",
	"jazzfree.com", "jcom.home.ne.jp", "jetable.org", "journalist.com", "jubii.dk", "jumpy.it", "juno.com",
	"k.ro", "kabelmail.de", "kablonet.com.tr", "kabsi.at", "kakao.com", "katamail.com", "kataweb.it",
	"keemail.me", "kems.net", "kindle.com", "km.ru", "knology.net", "kolabnow.ch", "kolabnow.com",
	"kolumbus.fi", "korea.com", "kpnmail.nl", "kpnplanet.nl", "land.ru", "laposte.net", "latinmail.com",
	"launchpad.net", "lavabit.com", "lawyer.com", "legalmail.it", "libero.it", "libertysurf.fr",
	"librelist.com", "lineone.net", "link.net", "link3.net", "linuxmail.org", "list.ru", "listbox.com",
	"liwest.at", "london.com", "love.com", "luukku.com", "lycos.com", "lycos.de", "m.evernote.com", "mac.com",
	"magenta.de", "mail-me.com", "mail.asana.com", "mail.tele.dk", "mail.telepac.pt", "mail2world.com",
	"mailbox.hu", "mailbox.org", "maildrop.cc", "mailer.me", "mailfence.com", "mailgun.org", "mailinator.com",
	"mailo.com", "mailo.fr", "mailparser.io", "mailsac.com", "maktoob.com", "manquehue.net",
	"marketplace.amazon.com", "me.com", "mediacombb.net", "members.ebay.com", "menanet.net", "menara.ma",
	"meta.ua", "mindspring.com", "mintemail.com", "mobily.com.sa", "movistar.es", "mozmail.com", "mtnl.net.in",
	"mts.net", "mts.rs", "mts.ru", "multiweb.nl", "mundo-r.com", "munich.com", "mweb.co.za", "mynet.com",
	"myrambler.ru", "myself.com", "myspace.com", "nate.com", "naver.com", "neostrada.pl", "nesma.net.sa",
	"net.hr", "netcabo.pt", "netcologne.de", "netease.com", "neti.ee", "netplus.ch", "netscape.com",
	"netscape.net", "netti.fi", "netvigator.com", "netvision.net.il", "netzero.com", "netzero.net", "neuf.fr",
	"newmail.ru", "nexgo.de", "ngs.ru", "nifty.com", "nl.rogers.com", "nm.ru", "noos.fr", "nordnet.fr",
	"ntlworld.com", "null.net", "numericable.fr", "nvbell.net", "o2.co.uk", "o2.pl", "o2mail.de", "o2online.de",
	"ocn.ne.jp", "odn.ne.jp", "ofir.dk", "oi.com.br", "omantel.net.om", "one.lt", "onet.eu", "onet.pl",
	"oninet.pt", "onionmail.org", "online.de", "online.ee", "online.nl", "online.no", "online.ua", "ono.com",
	"ooredoo.qa", "op.pl", "opayq.com", "optimum.net", "optinet.hr", "optonline.net", "optushome.com.au",
	"optusnet.com.au", "orange.co.uk", "orange.es", "orange.fr", "orange.jo", "orange.net", "orange.pl",
	"orcon.net.nz", "osnanet.de", "otenet.gr", "ozemail.com.au", "pacbell.net", "pacific.net.sg", "pandora.be",
	"paradise.net.nz", "paran.com", "parser.zapier.com", "passagen.se", "passfwd.com", "passinbox.com",
	"passmail.com", "passmail.net", "passport.com", "pchome.com.tw", "pec.it", "peoplepc.com", "personal.ro",
	"plala.or.jp", "planet.nl", "planet.tn", "plus.com", "plus.net", "plusnet.com", "plusnet.pl", "pm.me",
	"pobox.sk", "pochta.ru", "poczta.fm", "poczta.onet.eu", "poczta.onet.pl", "pop.com.br", "portugalmail.pt",
	"post.com", "post.cz", "post.sk", "posteo.de", "posteo.eu", "posteo.net", "pp.inet.fi", "privat.dk",
	"privaterelay.appleid.com", "prodigy.net", "prodigy.net.mx", "prokonto.pl", "proximus.be", "ptd.net",
	"ptt.rs", "purelymail.com", "q.com", "qatar.net.qa", "qip.ru", "qq.com", "qualitynet.net", "quick.cz",
	"quickline.ch", "quicknet.nl", "qwest.net", "r0.ru", "r7.com", "rakuten.jp", "rambler.ru", "rcn.com",
	"rdslink.ro", "rediffmail.com", "relay.firefox.com", "reply.craigslist.org", "representative.com",
	"riseup.net", "ro.ru", "roadrunner.com", "rogers.com", "romandie.com", "rr.com", "runbox.com",
	"safe-mail.net", "sancharnet.in", "sapo.pt", "sasktel.net", "satyam.net.in", "saudi.net.sa",
	"saunalahti.fi", "sbb.rs", "sbcglobal.net", "scarlet.be", "seed.net.tw", "sent.com", "sercomtel.com.br",
	"seznam.cz", "sfr.fr", "sharklasers.com", "shaw.ca", "sify.com", "simplelists.com", "simplelogin.co",
	"simplelogin.com", "simplelogin.fr", "simplelogin.io", "sina.cn", "sina.com", "sina.com.cn",
	"singnet.com.sg", "siol.net", "skiff.com", "sky.com", "skynet.be", "slingshot.co.nz", "slmail.me",
	"slmails.com", "smart-mail.de", "smile.net.il", "sneakemail.com", "snet.net", "so-net.ne.jp",
	"so-net.net.tw", "softbank.ne.jp", "sogou.com", "sohu.com", "solcon.nl", "sourceforge.net", "spamex.com",
	"spamgourmet.com", "spectrum.net", "speedy.com.ar", "spoko.pl", "spoluzaci.cz", "spray.se",
	"starhub.net.sg", "starmedia.com", "startmail.com", "stc.net.sa", "stofanet.dk", "streamyx.com",
	"suddenlink.net", "sunrise.ch", "suomi24.fi", "supereva.it", "superig.com.br", "superonline.com",
	"swbell.net", "swissonline.ch", "sympatico.ca", "systemli.org", "t-com.hr", "talktalk.co.uk",
	"talktalk.net", "tdc.dk", "tdcadsl.dk", "tds.net", "techie.com", "tedata.net.eg", "tele2.at", "tele2.ch",
	"tele2.fr", "tele2.nl", "tele2.se", "telecable.es", "telecentro.com.ar", "telefonica.net", "telenet.be",
	"telepac.pt", "teletu.it", "telfort.nl", "telia.com", "telia.se", "telkomsa.net", "telus.net",
	"temp-mail.org", "terra.cl", "terra.com", "terra.com.br", "terra.es", "terra.net.lb", "tesco.net",
	"throwawaymail.com", "tianya.cn", "tigo.com.gt", "tim.it", "tin.it", "tiscali.co.uk", "tiscali.cz",
	"tiscali.it", "tiscali.nl", "tiscalinet.it", "tlen.pl", "todoist.net", "tom.com", "topica.com", "topnet.tn",
	"toya.net.pl", "tpg.com.au", "trashmail.com", "ttmail.com", "ttnet.net.tr", "turk.net", "tut.by",
	"tutamail.com", "twc.com", "ua.fm", "uk.net", "ukr.net", "une.net.co", "unitel.co.kr", "unity-mail.de",
	"unitybox.de", "uol.com.br", "uolsinectis.com.ar", "upcmail.hu", "upcmail.ie", "upcmail.nl", "uqmobile.jp",
	"usa.com", "usa.net", "utanet.at", "vectra.pl", "veloxmail.com.br", "verizon.net", "versanet.de",
	"versatel.nl", "vfemail.net", "videotron.ca", "videotron.qc.ca", "vip.163.com", "vip.hr", "vip.qq.com",
	"vip.sina.com", "vipmail.hu", "virgilio.it", "virgin.net", "virginmedia.com", "vk.com", "vodafone.co.nz",
	"vodafone.com.tr", "vodafone.de", "vodafone.es", "vodafone.ie", "vodafone.it", "vodafone.ne.jp",
	"vodafone.nl", "vodafone.pt", "vodafonemail.de", "vodamail.co.za", "voila.fr", "volia.net", "volny.cz",
	"voo.be", "vp.pl", "vsnl.com", "vsnl.net", "vtr.net", "walla.co.il", "walla.com", "wanadoo.co.uk",
	"wanadoo.es", "wanadoo.fr", "web.de", "webmail.co.za", "welho.com", "westnet.com.au", "willcom.com",
	"wind.it", "windstream.net", "wmconnect.com", "wo.cn", "workmail.com", "worldonline.fr", "wowway.com",
	"wp.eu", "wp.pl", "writeme.com", "wxs.nl", "xfinity.com", "xmail.ru", "xs4all.nl", "xtra.co.nz", "ya.com",
	"ya.ru", "yahoogroups.com", "yam.com", "ybb.ne.jp", "yeah.net", "yemen.net.ye", "ymobile.ne.jp",
	"yopmail.com", "yopmail.fr", "youmail.dk", "zahav.net.il", "zapiermail.com", "zeelandnet.nl", "zen.co.uk",
	"ziggo.nl", "zipmail.com.br", "zohocloud.ca", "zonnet.nl", "zoznam.sk",
}

// PublicDomain reports a canonical domain that cannot be allowed whole: a
// host's where anyone can get an address, or an ending shared by many owners
// (co.uk, github.io).
func PublicDomain(domain string) bool {
	if suffix, _ := publicsuffix.PublicSuffix(domain); suffix == domain {
		return true
	}
	name, ending := registeredName(domain)
	if name == "" || slices.Contains(PublicMailNames, name) {
		return true
	}
	for d := domain; strings.Contains(d, "."); _, d, _ = strings.Cut(d, ".") {
		if _, found := slices.BinarySearch(PublicDomains, d); found {
			return true
		}
	}
	// A longer ending than registeredName knows: yahoo.<something>.<ending>.
	if suffix, _ := publicsuffix.PublicSuffix(domain); suffix != ending {
		owner := strings.TrimSuffix(domain, "."+suffix)
		return slices.Contains(PublicMailNames, owner[strings.LastIndexByte(owner, '.')+1:])
	}
	return false
}

// registeredName splits a domain into the name its owner registered and the
// ending it is under. name is "" when the domain is only an ending.
func registeredName(domain string) (name, ending string) {
	labels := strings.Split(domain, ".")
	n := len(labels) - 1
	if n >= 1 && len(labels[n]) == 2 && slices.Contains(SharedSecondLevels, labels[n-1]) {
		n--
	}
	if n == 0 {
		return "", domain
	}
	return labels[n-1], strings.Join(labels[n:], ".")
}
