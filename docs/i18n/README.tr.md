# fleet

<div align="center">

[English](../../README.md) | [Español](./README.es.md) | [Português](./README.pt.md) | [Deutsch](./README.de.md) | [Français](./README.fr.md) | [Italiano](./README.it.md) | [Nederlands](./README.nl.md) | [Polski](./README.pl.md) | **Türkçe** | [Русский](./README.ru.md) | [Українська](./README.uk.md) | [हिन्दी](./README.hi.md) | [বাংলা](./README.bn.md) | [中文](./README.zh.md) | [日本語](./README.ja.md) | [한국어](./README.ko.md) | [العربية](./README.ar.md) | [עברית](./README.he.md)

</div>

**Kendi yönettiğiniz genel amaçlı ajan filosu — herhangi bir model, yalıtılmış
sandbox içinde, bütçe sınırıyla, verilerinize bağlı.**

fleet, koca bir departmanın uykusunu kaçırmadan yapay zeka ajanlarını benimseme
yoludur: yerel çalıştırma sandbox içindedir, her tur bir bütçeye karşı ölçülür,
her kimlik bilgisi sunucu tarafında tutulur ve çalışan her kurulum sürümlenir;
böylece yarın yeniden çalışır — bir sonraki ekip üyesi için, bir takvime bağlı
olarak. MIT lisanslı, kendi altyapınızda: sizin işlem gücünüz, sizin veriniz,
sizin bilgi birikiminiz. Üretim araçlarının sahibi sizsiniz.

## Çalışırken görün

Tek hikâye, dört yüzey: **Chat içinde konuşup planlayın, zamanlanmış kontrol yapan
Patrols kurun, arayüzsüz Background tasks çalıştırın ve aynı filoyu terminalinizden
yönetin.** Bu otomatik ekran görüntüleri, dağıtılan web uygulamasını ve terminal
istemcisini deterministik test verileriyle gösterir
([nasıl üretildikleri](../generating-demo-gif.md)).

**Chat — konuşarak planlayın ve işi şekillendirin** _(otomatik ekran görüntüsü)_

![Fleet sohbet arayüzü — sorumlular ve gelir hesaplamasıyla altı haftalık müşteri başlangıç planı](../screenshots/web/chat.png)

**Patrols — zamanlanmış olarak kontrol yapan sohbetler** _(otomatik ekran görüntüsü)_

![Fleet Patrols — hafta içi takviminde anlaşma hızını ve harcamayı kontrol eden sohbet içi yinelenen patrol](../screenshots/web/patrols.png)

**Background tasks — sohbet olmadan, arka planda çalışır** _(otomatik ekran görüntüsü)_

![Fleet Background tasks — ajan yuvaları, görev sayıları, bekleyen zamanlayıcılar ve zamanlanmış çalıştırmalar](../screenshots/web/orchestrator.png)

**Terminal sohbeti (`fleet chat`) — aynı filo, kabuğunuzdan** _(otomatik ekran görüntüsü)_

![Fleet terminal sohbeti — TUI içinde görüntülenen zamanlanmış görev hatası incelemesi](../screenshots/tui/chat.png)

Daha fazlası: [tüm otomatik ekran görüntüleri](../screenshots/).

## İçindekiler

- [Çalışırken görün](#çalışırken-görün) · [Neden fleet](#neden-fleet) · [Kutudan çıktığı anda hazır](#kutudan-çıktığı-anda-hazır) · [Güven için tasarlandı](#güven-için-tasarlandı-yönetilen-denetlenebilir-yetkilendirme) · [Bir bakışta mimari](#bir-bakışta-mimari) · [Standartlar](#standartlar)
- [client-config paketi](#client-config-paketi-ajan-fikri-mülkiyetiniz-taşınabilir) · [Geliştirme](#geliştirme) · [Dağıtım](#dağıtım) · [fleet işletimi](#fleet-işletimi) · [Dokümantasyon](#dokümantasyon)
- [Elcano tarafından geliştirildi](#elcano-tarafından-geliştirildi-ticari-destek) · [Katkıda bulunma](#katkıda-bulunma) · [Teşekkürler](#teşekkürler) · [Lisans](#lisans)

## Neden fleet

Ekibiniz sürekli aynı ajan tariflerine — aynı istemlere, aynı bağlı araçlara, aynı
koruma sınırlarına — başvuruyorsa, bunları standartlaştıracağınız yer fleet'tir.

- **Herhangi bir model.** fleet kendi yerel ajan döngüsünü çalıştırır ve tek bir
  sağlayıcıya bağlı kalmak yerine **her görev için en iyi modeli** seçmenizi
  sağlar. Verilerinizi kimin göreceğine **model katmanında**, görev bazında siz
  karar verirsiniz ve yarın fikrinizi değiştirebilirsiniz.

- **Varsayılan olarak sandbox içinde.** Model tarafından üretilen yerel çalıştırma
  — bash, Python ve dosya G/Ç — bir sandbox içinde çalışır: varsayılan olarak
  rootless Podman ya da geçici bir Kubernetes pod'u. **Bunu aşan kestirme bir yol
  yoktur.** MCP çağrıları, ayrı bir broker alt süreci tarafından yürütülen ve
  belgelenmiş sunucu tarafı broker istisnasıdır; böylece kimlik bilgileri asla
  sandbox'a veya model bağlamına girmez
  ([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)).

- **İki yalıtım katmanı, tek yapılandırma satırı.** `sandbox.runtime: kata` (veya
  `libkrun`) ayarını yaptığınızda her sandbox konteyneri **adanmış bir KVM mikro
  sanal makinesine** dönüşür (her tur / zamanlanmış çalıştırma / kalıcı REPL
  sohbeti için bir adet) — artık kaçış için bir konteyner kırılması değil, bir
  hipervizör CVE'si gerekir; açılışta fail-closed ön kontrol çalışır.
  [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md).

- **Kontrollü maliyet.** Tur başına maliyet ve token **tavanları**, yineleme
  sınırı ve zaman aşımı — tavsiye değil, zorunlu olarak uygulanır. Kontrolden
  çıkan bir döngü açık uçlu bir fatura değil, tavanla sınırlı tek bir tura mal
  olur.

- **Verilerinize bağlı.** fleet [MCP](#standartlar) konuşur: dağıtım başına
  sunucu tarafında aracılık edilen çok hesaplı kimlik bilgileriyle bağlayıcı
  kataloğu, görev bazında araç seçimi ve kullanıcı başına barındırılan MCP
  bağlantıları.

- **Kurulumlarınız paketlenmiş halde.** Personalar, oyun kitapları, yetenekler
  (skills), bağlayıcılar, markalama ve varsayılan modeller sürümlenmiş bir
  **client-config paketi** içinde yaşar (aşağıya bakın) — bir kez standartlaştırın,
  her yerde yeniden kullanın.

- **MIT lisanslı ve gözlemlenebilir.** Her tur için yapılandırılmış gözlemci
  olayları — her araç çağrısı, sonuç, token sayısı ve maliyet — böylece bir ajanın
  ne yaptığını ve ne kadara mal olduğunu her zaman bilirsiniz.

## Kutudan çıktığı anda hazır

fleet ilk günden itibaren kullanıma hazırdır — aksi halde kendinizin bir araya
getirmesi gereken platform parçaları kutunun içindedir, test edilmiştir ve aynı
çekirdek tarafından yönetilir:

- **İki güven sınıfına ayrılmış MCP bağlayıcı kütüphanesi.** Kendi paketinizin
  bağlayıcıları sabit sunucu tarafı broker işlemleri olarak çalışır (modelin
  yazdığı sandbox kodu olarak değil); ayrıca **sağlayıcılar tarafından barındırılan
  yüzlerce doğrulanmış MCP sunucusundan** oluşan küratörlü dizin (GitHub, Google,
  Notion, Slack, Stripe, X, OpenRouter, Hugging Face, AWS, …) tek bir OAuth tıkı
  uzağınızdadır — kullanıcıların neye onay verdiğini bilmesi için her biri açıkça
  *Bundled* veya *Third-party* etiketi taşır
  ([`docs/MCP-CATALOG.md`](../MCP-CATALOG.md)). Satır içi `http_tools`, ayrı bir
  MCP alt süreci olmadan "sadece şu REST uç noktasını çağır" durumlarını karşılar.
- **Bir cron sarmalayıcısı değil, gerçek bir zamanlayıcı.** Açlık önlemeli öncelik
  kuyrukları, geri çekilmeli (backoff) yalnızca geçici hata yeniden denemeleri, SLA
  takibi, dead-letter + yeniden oynatma, görev bazında sandbox sınırları,
  yapılandırılmış JSON çıktısı (`output_schema`), canlı SSE çalıştırma akışları,
  toplu işlem/içe aktarma/dışa aktarma ve yaklaşan çalıştırmalar görünümü. Her ayar
  ve varsayılan değer: [`docs/FEATURE-NOTES.md`](../FEATURE-NOTES.md).
- **Kendi ekosisteminiz için otomasyon yüzeyi.** CI, cron, botlar veya diğer
  görevlerden yönetilen ajan işlerini kuyruğa almak ve tüketmek için tipli API
  anahtarları + OpenAPI tanımlı HTTP API
  ([`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md)); iş başlatmak için gelen
  HMAC webhook'ları ve e-posta tetikleyicileri; iş tamamlandığında giden imzalı
  webhook, e-posta ve tarayıcı anlık bildirimleri.
- **Güvenilebilecek bellek.** Onay kapılı yazmalar, sabitleme/emekliye ayırma yaşam
  döngüsü ve insan onaylı üzerine yazma ile tipli ve kaynak izli kullanıcı belleği
  ([`docs/MEMORY.md`](../MEMORY.md)).
- **Ekip yüzeyleri.** Paylaşılan talimatlar + seçilmiş bağlayıcılar + paylaşılan
  bellek içeren projeler/alanlar, ekip RBAC'ı, salt okunur paylaşım bağlantıları,
  sohbet dallanması ve sohbet etiketleri.
- **Ajanlarınız için kalite kapıları.** Zamanlanmış bir çalıştırmanın başarılı
  sayılmasından önce yapılan işi görev tanımına göre yeniden kontrol eden isteğe
  bağlı çalıştırma sonu doğrulayıcı (yedek veya doğrulayıcı model yapılandırıldığında
  etkindir, [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)); çalıştırma başına
  hata analizi; isteğe bağlı PII karartma.
- **Üç çalışma biçimi ve bir terminal istemcisi.** **Chat** (*Konuşarak planlayın*),
  **Patrols** (*Rehberli Patrol Launchpad veya `chat_patrol` ile zamanlanmış kontrol
  yapan sohbetler*), **Background tasks** (*Sohbet olmadan çalışır*) ve tam özellikli
  terminal istemcisi (`fleet chat`) — hepsi aynı yönetilen API üzerindeki ince
  görünümlerdir.
- **Tam RTL desteği dahil 18 yerleşik arayüz dili.** Web arayüzü 18 dilde
  yerelleştirilmiş olarak gelir — İngilizce, İspanyolca, Portekizce, Almanca,
  Fransızca, İtalyanca, Felemenkçe, Lehçe, Türkçe, Rusça, Ukraynaca, Hintçe,
  Bengalce, Basitleştirilmiş Çince, Japonca, Korece, Arapça ve İbranice — Arapça ve
  İbranice için kutudan çıktığı anda tam sağdan sola (RTL) yerleşim desteğiyle.

## Güven için tasarlandı: yönetilen, denetlenebilir yetkilendirme

Ajan benimsemenin zor kısmı artık teknik değil — gerçek engeller insanidir: *işe
yarıyor mu, güvenebilir miyim ve kontrolü devretmeye hazır mıyım?* fleet her
"evet"i vaatlerle değil mühendislikle kazanır: sandbox'lar, bütçeler, onaylar ve
denetlenebilir kayıtlar.

**İşi tekrarlanabilir şekilde yapabilir mi?** Ajanın tüm kurulumu — istemler,
personalar, oyun kitapları, yetenekler, bağlayıcılar, varsayılan modeller —
**sürümlenmiş bir pakettir** (düz bir git deposu); böylece işe yarayan kurulum bir
sonraki seferde, bir sonraki kişi için ve bir takvime göre yeniden çalışır. Her tur
yapılandırılmış **gözlemci olayları** (her araç çağrısı, sonuç, token, maliyet)
yayınlar; böylece işi yalnızca son yanıta değil, izine bakarak değerlendirirsiniz.

**Bu görevi ona emanet edebilir miyim?** Gerçekten devreye giren sınırlar — maliyet
tavanı, token tavanı, yineleme sınırı, zaman aşımı — ve tur başına kalıcı denetim
izi. fleet yürütmeyi baştan sona kendi yönetir: yalnızca dışarıdan gözlemleyebildiği
kendi kendine çalışan bir ajan yoktur, dolayısıyla günlük gerçekten neyin
çalıştığını kaydeder.

**Kontrolü devrederken kendimi rahat hisseder miyim?** Ajanın doğrudan yetkisi
yoktur: modelin ürettiği her yerel araç çağrısı ana makine politikası altında
sandbox'tan geçer (isteğe bağlı olarak bir KVM mikro sanal makinesi), kimlik
bilgileri ana makine tarafında kalır, hassas işlemler kapsamlı oturum kurallarına
(araç veya argüman desenine göre) sahip bir **varsayılan-ret izin ver/reddet kartı**,
liste argümanı daraltmalı gruplanmış onaylar ve sohbet başına yalnızca insanın
açabileceği açık bir **Auto-approve** (`⚡`) anahtarı sunar (asla çalışma alanı
genelinde değildir ve model tarafından yükseltilemez; üçüncü taraflara giden
e-postalar, yalnızca işleyici onayları ve `critical_tool_no_session_approval`
araçları yine de açık kart gerektirir). **Patrols** (`chat_patrol` — Patrol
Launchpad veya sohbet içi Patrol çubuğu üzerinden yinelenen takvim veya tek seferlik
zamanlayıcıyla kontrol yapan sohbetler) sohbet dökümünü, çalışma alanı dosyalarını,
Python durumunu ve bağlayıcıları korur, yalnızca sohbet sahibine gönderilen özet
e-postaları önceden onaylar ve onaylanmamış hassas işlemleri onaylandığında patrol
turunu otomatik olarak devam ettiren 24 saatlik kartlarda bekletir
([`docs/CHAT-PATROLS.md`](../CHAT-PATROLS.md),
[`docs/CONVERSATION-AUTO-APPROVE.md`](../CONVERSATION-AUTO-APPROVE.md)).
Arayüzsüz arka plan görevleri fail-closed kalır — varsayılan olarak ağa kapalıdır ve
çalıştırma sonu doğrulayıcıyla çalışır
([`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md)). Süreç dışı MCP adres alanı sınırı,
paket MCP sunucuları, satır içi HTTP araçları ve çalıştırma başına barındırılan MCP
istemcileri için etkindir. Uzak MCP OAuth ve bağlayıcı HTTP uç noktaları ise üst
süreç kontrol düzlemi kodu olarak kalır
([ADR-0040](../adr/0040-child-owned-remote-mcp-runtime.md)). Dikkat edilmesi gereken
bir nokta: paketin kendi sunucu tarafı MCP sunucuları tasarım gereği aracılık edilen
kimlik bilgilerini *alır*, bu nedenle pakete yazma erişimini üretim erişimi gibi
değerlendirin ([`SECURITY.md`](../../SECURITY.md)).

## Bir bakışta mimari

Tek bir `fleet` süreci hem **etkileşimli gerçek zamanlı sohbeti** (SSE üzerinden
akışla) hem de yinelenen arka plan ajan görevleri için **zamanlama motorunu**
çalıştırır — her ikisi de **tek** birleşik ajan çalışma zamanı
(`internal/agentcore`) tarafından yönetilir ve her ikisi de araç çağrılarını
**aynı** sandbox içinde yürütür: varsayılan olarak sunucuda rootless Podman ya da
`FLEET_SANDBOX_BACKEND=kubernetes` altında geçici pod'lar
([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)).

## Standartlar

fleet açık protokoller üzerine kuruludur:

- **[MCP](https://modelcontextprotocol.io)** — bağlayıcı kataloğu (stdio + HTTP) ve
  barındırılan MCP sunucularına kullanıcı başına OAuth
  ([ADR-0009](../adr/0009-per-user-remote-mcp-oauth.md)).
- **[Agent Skills](https://github.com/anthropics/skills)** ve
  **[Agent Plugins](https://agent-plugins.org)** — paketin `skills/` ve `plugins/`
  dizinlerinden yüklenen paketlenmiş yetenekler
  ([`docs/AGENT-PLUGINS.md`](../AGENT-PLUGINS.md)).
- **[A2A](https://a2a-protocol.org)** — fleet'i bir ajan olarak çağırın veya uzak
  A2A ajanlarına iş devredin. Varsayılan olarak kapalıdır (`FLEET_A2A_ENABLED`)
  ([`docs/A2A.md`](../A2A.md)).
- **[ACP](https://agentclientprotocol.com)** — `fleet acp`, ACP istemcilerinin
  (Zed, JetBrains, Neovim, Emacs) yönetilen fleet turlarını çalıştırmasını sağlar;
  Buzz ise fleet'in parçası olmayan ayrı bir bağdaştırıcı olan
  [`fleet-buzz-bridge`](https://github.com/ElcanoTek/fleet-buzz-bridge) üzerinden
  bağlanır ([`docs/ACP.md`](../ACP.md)).
- **OpenAPI 3.1** — yönlendirici ve rota kataloğundan üretilen orkestratör HTTP API
  ([`docs/openapi.yaml`](../openapi.yaml)); web uygulamasının tipleri de bundan
  üretilir ve sapma durumunda CI başarısız olur
  ([`docs/HTTP-CONTRACTS.md`](../HTTP-CONTRACTS.md)). Sohbet rotaları
  [`docs/INPUT-QUEUE.md`](../INPUT-QUEUE.md) dosyasında belgelenmiştir.

## client-config paketi: ajan fikri mülkiyetiniz taşınabilir

fleet müşteriye özgü **hiçbir** içerik barındırmaz. Ajanlarınızın nasıl davranacağını
belirleyen her şey, fleet'in veritabanı veya ikili dosyası içinde değil, sahibi
olduğunuz düz bir git deposu veya dizin olan **client-config paketi**
(`FLEET_CLIENT_CONFIG_DIR`) içinde yaşar:

- **`manifest.yaml`** — markalama, varsayılan modeller, MCP kataloğu, araç politikası, sandbox bloğu
- **`system_prompts/`**, **`personas/`**, **`protocols/`** — temel istemler, ajan profilleri, oyun kitapları
- **`skills/`** ve **`plugins/`** — [Agent Skills ve Agent Plugins](#standartlar)
- **`mcp/`** — MCP bağlayıcılarınız (+ `requirements.txt`)
- **`sandbox/Containerfile`** — araç çağrılarınızın içinde çalıştığı tam konteyner imajı

Bu dosyalar işinizin gerçekte nasıl yürüdüğünü kodlar; bu yüzden tam mülkiyet
önemlidir. Sürümlenmiş ve açık protokoller üzerine kurulu kurulumunuz sizinle
birlikte taşınır — ekip bazında çatallayın, kurumlar arasında paylaşın veya MCP
uyumlu başka bir platforma yönlendirin. Sözleşme:
[`config/default/README.md`](../../config/default/README.md).

Başlamanın üç yolu vardır: **yalın çalıştırma** (depo içindeki genel paket — ilk
inceleme için ideal), **herkese açık bir şablonu çatallama** (tek sunucu için
[`example-config`](https://github.com/ElcanoTek/example-config), küme için
[`example-kubernetes-config`](https://github.com/ElcanoTek/example-kubernetes-config)
— üst-alt ilişkisi olmayan eş şablonlar) veya **kendi özel deponuzu gösterme**
(sunucunun klonlamak için salt okunur fine-grained PAT'a ihtiyacı vardır).
`bootstrap --client-config <git-url[#sha-or-tag]|path>` bunu kurar; **üretimde
referansı (ref) sabitleyin** — paket sunucu tarafında servis kimliğiyle çalışır
([`SECURITY.md`](../../SECURITY.md)), bu nedenle paket değişikliği sessiz bir çekme
değil, bilinçli bir operatör işlemi olmalıdır.

## Geliştirme

```
make build      # compile-check ./... and emit ./fleet
make test       # the tagged Go test suite
make lint       # golangci-lint, ruff, migration + workflow/shell lint
make ci-local   # the fast PR gates (Go + web), locally
```

Tam derleme/test iş akışı (Postgres destekli Go test paketleri, web uygulaması,
Playwright e2e testleri) ve dizin haritası için [`AGENTS.md`](../../AGENTS.md)
dosyasına bakın; [`ONBOARDING.md`](../../ONBOARDING.md) klonlamadan ilk tura kadar
olan yolu kapsar.

### Yerelde tek bir görev çalıştırma (`fleet task run`)

`fleet task run`, **tek bir görev YAML dosyasını** yerelde sonuna kadar çalıştırır —
sunucu yok, veritabanı yok — üretim zamanlayıcısının kullandığı **aynı yönetilen
çalışma zamanı** üzerinden (sandbox ve kimlik bilgisi aracılığı dahil). İkinci bir
yürütme yolu değil, bir hata ayıklama giriş noktasıdır.

```
fleet task run --log out.json path/to/task.yaml               # run one task through the governed runtime
scripts/run_workflow_live.sh docs/examples/local-task.yaml    # or: build the sandbox image, isolate a workspace, tail a log
```

Görev şeması için [`docs/examples/local-task.yaml`](../examples/local-task.yaml)
dosyasına bakın (zamanlanmış görev oluşturma yapısının hafif bir yansıması).

## Dağıtım

fleet, **tek bir dikey ölçeklenen sunucuda** **tek** bir `fleet` süreci olarak
çalışır: aynı süreç hem web arayüzünü — ikili dosyanın içine derlenmiş bir React
SPA — hem de sohbet ve orkestratör arka uçlarını süreç içi çağıran `/api/*`
rotalarını sunar ([ADR-0091](../adr/0091-go-serves-the-browser-tier.md)); Caddy
önünde TLS ile durur ve genel `/v1` API'sini (ayrıca `/api-info`, A2A ajan kartı,
`/triggers/*` ve `/webhooks/*`) doğrudan bu arka uçlara yönlendirir. Tek sunucu
tasarım gereğidir — çökme kurtarma tek sahipli veritabanı kiralamaları kullanır ve
işçi sınırı süreç başına bir semafor ile yönetilir; bu nedenle fleet daha fazla
kopya ekleyerek değil, daha güçlü bir sunucuya geçerek ölçeklenir.

Temiz bir Fedora sunucusunda tek satır yeterlidir — `main` dalını `/opt/fleet/src`
dizinine klonlar ve etkileşimli bootstrap'i çalıştırır (servis, web arayüzü + TLS
alan adı, OpenRouter anahtarı, SSO anahtarı, yöneticiler):

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash
```

Katılımsız kurulum için bootstrap bayraklarını iletin:

```sh
curl -fsSL https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh | sudo bash -s -- \
  --postgres=local --enable-web --domain fleet.example.com \
  --client-config https://github.com/ElcanoTek/example-config.git
```

Otomasyonda, başarısız bir indirmenin adımı durdurması için betiği önce indirin
(`bash`'e pipe edilen boş bir indirme 0 ile çıkar) ve TTY ayıran bir çalıştırıcının
bootstrap'i istem bekler halde bırakmaması için stdin'i `/dev/null`'dan besleyin:

```sh
curl -fsSLo /tmp/fleet-install.sh https://raw.githubusercontent.com/ElcanoTek/fleet/main/install.sh \
  && sudo bash /tmp/fleet-install.sh --postgres=local --enable-service --client-config <bundle> </dev/null
```

Bundan sonra `fleet status`, `sudo fleet doctor` ve `sudo fleet update` kullanın
(checkout ve kurulu ikili dosyalar root mülkiyetindedir). Tasarım notu:
[`docs/INSTALLER.md`](../INSTALLER.md).

**→ Tam dağıtım kılavuzu** — sunucu boyutlandırma, tek komutluk web + Caddy/TLS
yığını, env dosyası ve tüm seçenekler: **[`docs/DEPLOYMENT.md`](../DEPLOYMENT.md)**.

**Kubernetes ortamı mı kullanıyorsunuz?** fleet birinci sınıf bir küme yolu da
sunar ([ADR-0049](../adr/0049-kubernetes-backend-split-control-plane.md)): tek
kopyalı kontrol düzlemi için bir Helm chart'ı (`deploy/helm/fleet`) ve
`FLEET_SANDBOX_BACKEND=kubernetes` ile **geçici pod'lar** olarak çalışan ajan
sandbox'ları — aynı döngü, aynı güvenlik modeli, tek bir arka uç anahtarı. Bkz.
**[`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md)**.

## fleet işletimi

Operatör yaşam döngüsü tek sunucuda **bootstrap → update → status** şeklindedir.
Sunucu `fleet serve` ile çalışır; diğer tüm komutlar idempotent operatör CLI'sıdır
(her biri bir `fleet` alt komutuyla sarmalanmış bir `scripts/` kabuk betiğidir).
Her servis başlangıçta kendi veritabanı geçişlerini otomatik uygular.

| Komut | Ne yapar |
|---|---|
| `fleet bootstrap` | bir sunucuyu hazırlar (Postgres, imzalı sürüm ikilisi, systemd, isteğe bağlı web + TLS) — Go veya Node gerekmez |
| `fleet update` | en yeni imzalı sürümü kurar: doğrular, atomik olarak değiştirir, yeniden başlatır, sağlık kontrolünden geçirir, hatada otomatik geri alır |
| `fleet release rollback` | önceki ikiliyi (`fleet.prev`) geri yükler, yeniden başlatır, sağlık kontrolünden geçirir |
| `fleet status` / `fleet diagnose` | hızlı sağlık raporu / hassas verileri temizlenmiş destek paketi |
| `fleet doctor` | sunucu düzeyindeki sapmaları teşhis eder **ve onarır** (paketler, podman ön koşulları, unit sapmaları; ayrıca Settings → Admin → System checks altında salt okunur görünür) |
| `fleet restart` · `stop` · `logs` | servis yaşam döngüsü |
| `fleet chat [--email you@org]` | ajan için terminal TUI (token sunucu üzerinde otomatik okunur) |
| `fleet backup` / `fleet restore` | felaket kurtarma ([`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md)) |
| `fleet timers install` | mevcut bir sunucuda günlük yedekleme/bakım systemd zamanlayıcılarını kurar ve etkinleştirir ([`docs/TIMERS.md`](../TIMERS.md)) |
| `fleet version` | derleme kimliği — tarih tabanlı sürüm + revizyon, örn. `2026.09.04.2 (a1b2c3d4e5f6)` ([`docs/VERSIONING.md`](../VERSIONING.md)) |

**→ Tam operatör el kitabı** — env dosyası, client-config checkout'u, her komutun
ayrıntıları, süreç günlükleri ve yedekleme/geri yükleme:
**[`docs/OPERATORS.md`](../OPERATORS.md)**.

## Dokümantasyon

Bu README'nin bir el kitabı değil, bir yönlendirme belgesi olarak kalması için
derin referanslar [`docs/`](../) dizininde bulunur:

| Belge | Neleri kapsar |
|---|---|
| [`docs/DEPLOYMENT.md`](../DEPLOYMENT.md) | Tam dağıtım kılavuzu — sunucu boyutlandırma, tek komutluk web + Caddy/TLS yığını, seçenekler |
| [`docs/VERSIONING.md`](../VERSIONING.md) | Sürümler: tarih tabanlı (`vYYYY.MM.DD.N`), `main` dalına her yeşil push'ta otomatik etiketlenir, kimse sürüm numarası yazmaz |
| [`docs/DEPLOYMENT-KUBERNETES.md`](../DEPLOYMENT-KUBERNETES.md) | Birinci sınıf yol olarak Kubernetes — Helm chart, `kubernetes` sandbox arka ucu (geçici pod'lar olarak ajan sandbox'ları), kind kılavuzu + üretim kontrol listesi |
| [`docs/OPERATORS.md`](../OPERATORS.md) | Operatör el kitabı — env dosyası, client-config checkout'u, her yaşam döngüsü komutu |
| [`docs/CONFIGURATION.md`](../CONFIGURATION.md) | Her ortam değişkeni — tip, varsayılan, gizli olup olmadığı — yapılandırma kaydından üretilir; `fleet config explain` bir sunucunun değerlerini gösterir |
| [`docs/AGENT-RUNTIME.md`](../AGENT-RUNTIME.md) | Ajan çalışma zamanı mekaniği — tur başına sandbox, tavanlar, sıkıştırma, doğrulayıcı, yapıtlar |
| [`docs/SANDBOX-RUNTIMES.md`](../SANDBOX-RUNTIMES.md) | Sandbox OCI çalışma zamanları — `runc` / Kata / libkrun yalıtım katmanları |
| [`docs/BACKUP_RESTORE.md`](../BACKUP_RESTORE.md) | Felaket kurtarma — her iki veri deposunun yedeklenmesi + geri yüklenmesi |
| [`docs/WEBHOOK-SIGNING.md`](../WEBHOOK-SIGNING.md) · [`docs/TESTING.md`](../TESTING.md) | Webhook HMAC imzalama · test paketi + sahte LLM (fake-LLM) bağlantı noktası |
| [`docs/SCANNING.md`](../SCANNING.md) | Tarama yığını — hangi tarayıcı neden sorumlu ve birleştirmeyi gerçekten ne engeller |
| [`docs/BUILDING-ON-FLEET.md`](../BUILDING-ON-FLEET.md) | Otomasyon katmanı olarak HTTP API — anahtarlar, iş başlatma, yapılandırılmış çıktı tüketme |
| [`docs/MCP-CATALOG.md`](../MCP-CATALOG.md) | Bağlayıcı kataloğu — bundled ve third-party güven sınıfları |
| [`docs/README.md`](../README.md) | Tam dokümantasyon dizini — sorulara göre her tasarım notu, el kitabı ve ADR |
| [`docs/adr/`](../adr/) | Mimari Karar Kayıtları (ADR) — pazarlığa kapalı değişmezlerin *nedenleri* |
| [`SECURITY.md`](../../SECURITY.md) · [`CONTRIBUTING.md`](../../CONTRIBUTING.md) | Güvenlik açığı bildirme · katkıda bulunan iş akışı + CI kapıları |

## Elcano tarafından geliştirildi (ticari destek)

fleet, **ElcanoTek** tarafından geliştirilmiştir. Bu depodaki her şey MIT lisanslı
eksiksiz platformdur — gizli tutulmuş bir kurumsal sürüm yoktur. Bir **Elcano
iş birliğinin** eklediği şey, bunu inşa eden ekibin doğrudan sizin yığınınızda
çalışmasıdır:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="../img/open-source-vs-elcano-dark.svg">
  <img alt="Bu depodaki her şey eksiksiz açık kaynaklı fleet platformudur; bir Elcano iş birliği özel MCP bağlayıcıları, veri entegrasyonları, ek yetenekler, saha mühendisliği, üretime hazır iş akışları ve destek ekler" src="../img/open-source-vs-elcano-light.svg">
</picture>

- **Saha mühendisliği (forward-deployed).** Elcano mühendisleri ekibinizle
  birlikte çalışır, çalışanlarınızın zaten sohbette yürüttüğü iş akışlarını alır ve
  üretime hazır hale getirir: zamanlanmış, izlenen, bütçeli ve doğrulanmış.
- **Özel MCP bağlayıcıları ve veri entegrasyonları.** İşinizin gerçekten yaşadığı
  sistemlere özel bağlayıcılar — sizin dağıtımınız için geliştirilir, kimlik
  bilgisi aracılığı yapılır ve bakımı sürdürülür.
- **Ek yetenekler.** Elcano'nun bu deponun ötesinde geliştirdiği ve işlettiği
  ajanlar ve servisler — e-posta odaklı ajanlar, izleme ve analiz araçları ile
  alana özgü diğer parçalar, client-config paketinize paketlenmiş olarak.
- **Dağıtım, destek ve işletim.** Altyapınızda ayağa kaldırılan ve sağlıklı
  tutulan filolar — yükseltmeler, sandbox imajları ve model değişiklikleri yayına
  alınmadan önce değerlendirmelerden (eval) geçer.

İş birlikleri depoyu küçültmez: müşteriye özgü çalışmalar her müşterinin kendi
yapılandırma paketinde kalır ve platform iyileştirmeleri burada, açık biçimde
yayınlanır.

[elcanotek.com](https://elcanotek.com) ·
[hello@elcanotek.com](mailto:hello@elcanotek.com)

## Katkıda bulunma

Katkılarınız memnuniyetle karşılanır — derleme/test iş akışı, dal/PR kuralları ve
CI kapıları için [`CONTRIBUTING.md`](../../CONTRIBUTING.md) dosyasına bakın. Lütfen
[`CODE_OF_CONDUCT.md`](../../CODE_OF_CONDUCT.md) belgesini de okuyun. Bir güvenlik
sorununu gizli olarak bildirmek için [`SECURITY.md`](../../SECURITY.md) dosyasına
bakın.

## Teşekkürler

fleet mükemmel açık kaynak projelerin ve açık standartların omuzlarında yükselir.
Bunların arkasındaki ekiplere ve topluluklara teşekkür ederiz:

- **[Podman](https://github.com/containers/podman)** — rootless, daemonsuz
  konteynerler — modelin ürettiği her `bash`, `run_python` ve dosya G/Ç çağrısının
  içinde çalıştığı varsayılan sandbox arka ucu.
- **[Kata Containers](https://katacontainers.io)** ve
  **[libkrun](https://github.com/containers/libkrun)** — fleet'in isteğe bağlı
  hipervizör yalıtım katmanının arkasındaki OCI çalışma zamanları: `sandbox.runtime`
  ayarını yapın ve her sandbox konteyneri, aynı Podman çağrısına değişiklik
  olmadan bağlanan kendi konuk çekirdeğine sahip adanmış bir KVM mikro sanal
  makinesine dönüşsün.
- **[Fedora](https://fedoraproject.org)** — `fedora-minimal`, varsayılan sandbox'ın
  temel imajıdır ve bu iş için piyasadaki en güvenli taban olduğuna inanıyoruz:
  kasıtlı olarak küçük bir imaj (daha küçük saldırı yüzeyi), tüm dağıtımlar
  arasındaki en hızlı CVE yanıt hatlarından biriyle desteklenir ve tüm Python veri
  yığını çalışma zamanında `pip` yerine **imzalı Fedora RPM paketleri** olarak
  kurulur — binlerce PyPI arşiv dosyası yerine tek bir denetlenmiş tedarik zinciri.
  fleet yuvarlanan (rolling) etiketi takip eder, böylece sunucudaki her yeniden
  derleme güncel yamaları alır ve Grype taramaları bu iddiayı doğrulamayı sürdürür.
- **[Model Context Protocol](https://modelcontextprotocol.io)**,
  **[Agent Skills](https://github.com/anthropics/skills)** ve
  **[Agent Plugins](https://agent-plugins.org)** — araçlar, paketlenmiş yetenekler
  ve bunları taşıyan taşınabilir paketler için açık standartlar. fleet, kimlik
  bilgisi aracılıklı bir katalog üzerinden MCP (stdio + HTTP) konuşur ve
  yeteneklerle eklentileri doğrudan client-config paketinden yükler.
- **[A2A](https://a2a-protocol.org)** ve
  **[ACP](https://agentclientprotocol.com)** — fleet'in diğer ajanlarla ve
  insanların halihazırda çalıştığı istemcilerle iletişim kurmak için kullandığı açık
  ajandan ajana (agent-to-agent) ve ajan-istemci (agent-client) belirtimleri.
- **[Charmbracelet](https://github.com/charmbracelet)** — fleet baştan sona Charm
  yığınına dayanır: **[Fantasy](https://github.com/charmbracelet/fantasy)** çok
  sağlayıcılı ajan çalıştırma döngüsünün altındaki Go çatısıdır ve `fleet chat`
  terminal istemcisi **[Bubble Tea](https://github.com/charmbracelet/bubbletea)**,
  **[Bubbles](https://github.com/charmbracelet/bubbles)**,
  **[Lip Gloss](https://github.com/charmbracelet/lipgloss)** ve
  **[Glamour](https://github.com/charmbracelet/glamour)** üzerine kuruludur —
  README'deki TUI demosunu kaydeden **[vhs](https://github.com/charmbracelet/vhs)**
  ve statik ekran görüntülerini oluşturan
  **[freeze](https://github.com/charmbracelet/freeze)** ile birlikte.
- **[OpenRouter](https://openrouter.ai)** — fleet'in "herhangi bir model, her görev
  için doğru olanı" tasarımını destekleyen birleşik, sağlayıcıdan bağımsız model
  yönlendirmesi.

## Lisans

fleet, [MIT Lisansı](../../LICENSE) altında yayımlanmaktadır.

Web arayüzü **Flag tasarım sisteminden** dosyalar içerir — Telif Hakkı (c) 2026
ElcanoTek, Inc. — MIT; özet değerleriyle birlikte [`flag.lock`](../../flag.lock)
dosyasında listelenmiştir ve lisans metni yanlarında
[`web/src/app/FLAG-LICENSE`](../../web/src/app/FLAG-LICENSE) olarak yer alır.
Yazı tipleri kendi lisanslarını korur (Nebula Sans: SIL OFL 1.1; Hack: MIT +
Bitstream Vera) ve `web/src/app/fonts/` altındaki yazı tipi dosyalarıyla birlikte
taşınır.

Simgeler: Flag'in `core-icons.svg` dosyasındaki bazı glifler Lucide
(https://lucide.dev), ISC Lisansı temel alınarak çizilmiştir — tam bildirim
eklenmiş sprite dosyasının üst kısmında korunmaktadır
(`web/public/icons/core-icons.svg`).
