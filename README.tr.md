<div align="center">

<img src="web/public/logo.svg" alt="rootStation" width="220">

# rootStation Broadcast Server

**Kendi sunucunda radyo ve canlı video; sana ve her istasyon sahibine bir web paneli.**

Radyoda Icecast veya SHOUTcast’in yerine geçer: Yayın programların eskisi gibi bağlanır, yayıncı düşse bile
dinleyicilerin bağlantısı kopmaz. Videoda OBS Studio’nun yayınını alır ve her tarayıcıya ulaştırır.

[![CI](https://github.com/alptekinsunnetci/rootstation/actions/workflows/ci.yml/badge.svg)](https://github.com/alptekinsunnetci/rootstation/actions/workflows/ci.yml)
[![Lisans: ücretsiz kullanım](https://img.shields.io/badge/lisans-ücretsiz_kullanım-c92a5b)](#lisans)
![Go 1.27](https://img.shields.io/badge/Go-1.27-00add8?logo=go&logoColor=white)
![Docker Compose](https://img.shields.io/badge/Docker-Compose-2496ed?logo=docker&logoColor=white)
![amd64 ve arm64](https://img.shields.io/badge/platform-amd64_%7C_arm64-555)

[English](README.md) · **Türkçe**

[Hızlı başlangıç](#hızlı-başlangıç) · [Özellikler](#özellikler) · [Ekran görüntüleri](#ekran-görüntüleri) · [Nasıl çalışır](#nasıl-çalışır) · [Belgeler](#belgeler) · [Lisans](#lisans)

</div>

![Paneldeki istasyon listesi](docs/images/stations.png)

## Hızlı başlangıç

Compose eklentisiyle birlikte [Docker](https://docs.docker.com/engine/install/) gerekir.

```sh
git clone https://github.com/alptekinsunnetci/rootstation.git
cd rootstation
./install.sh
```

Betik iki alan adı sorar, imajları derler, her şeyi başlatır ve panel adresini bir kurulum koduyla birlikte gösterir.
İlk derleme birkaç dakika sürer; bir sürümün [hazır imajlarıyla](docs/install.md#ready-made-images) yaklaşık bir dakika.

**Yalnızca denemek için** alan adlarını boş bırak. Panel `http://127.0.0.1:8080` adresinde, yayınlar 8000 portunda açılır.

**Gerçek kullanım için** bir Linux sunucu (amd64 veya arm64, 4 GB bellek), ona yönlenmiş iki alan adı ve açık 80, 443
ve 8000 portları gerekir. Sertifikalar kendiliğinden gelir. “Do you provide hosting services in Turkey (law no. 5651)?”
sorusuna Türkiye’de yer sağlayıcıysan `y` yaz. Adım adım: [docs/install.md](docs/install.md) (İngilizce)

Sonra panelde istasyonu ekle ve yayın programına şunları gir:

| Ayar | Değer |
|---|---|
| Sunucu türü | Icecast 2 |
| Adres ve port | `yayin.site.com`, TLS ile `443` veya şifresiz `8000` |
| Mount | `/radyo1/canli`, istasyonun **Bağlantı** sayfasında yazar |
| Program iki parçalı mount kabul etmiyorsa | `/radyo1_canli` |
| Kullanıcı adı | `source` |
| Şifre | İstasyonu eklerken bir kez gösterilir |
| Format | MP3, AAC, Ogg Vorbis, Opus veya FLAC |

BUTT, Mixxx, Liquidsoap, AzuraCast ve rootStation için ayrıntılar: [docs/encoders.md](docs/encoders.md)

**Video için** istasyonu eklerken *Video* seç. OBS Studio’da sunucu olarak `rtmps://yayin.site.com:443/live`, yayın anahtarı olarak
**Bağlantı** sayfasındaki anahtarı gir. Görüntü ve ses ayarları: [docs/video.md](docs/video.md) (İngilizce)

## Özellikler

**Radyo**

- **Ses geldiği gibi dağıtılır**, yeniden kodlanmaz: MP3, AAC, Ogg Vorbis, Opus ve FLAC.
- **Yayıncı düşünce yayın bitmez.** Kısa bir bekletmenin ardından yedek yayın, sonra yedek dosya girer; yayıncı dönünce
  program da döner. Dinleyicinin bağlantısı kopmaz.
- **Aynı kaynaktan iki dinleme yolu:** Icecast uyumlu akış ve Wi-Fi ile mobil veri arasındaki geçişte kopmayan HLS. İstasyon
  bazında daha düşük HLS kaliteleri eklenebilir.
- **HTTPS kendiliğinden gelir.** Let’s Encrypt sertifikaları alınır ve yayın kesilmeden yenilenir.
- **Birden çok sunucu.** Kenar sunucular dinleyicileri paylaşır. Biri durursa dinleyicileri diğerine geçer.

**Video**

- **Radyo veya video:** İstasyon eklenirken seçilir. Video istasyonu OBS Studio gibi programlardan H.264 ve AAC yayını RTMP ile,
  HTTPS portundan şifreli (RTMPS) olarak alır; düşük gecikmeli HLS ile dağıtır.
- **Her hatta uygun kalite:** Yayının daha küçük sürümleri üretilebilir; oynatıcı aralarında kendisi geçer.
- **SRT:** Mobil ve uzak yayıncılar için; her zaman şifrelidir, yolda kaybolan veri yeniden gönderilir.
- **WebRTC:** İzleyiciler görüntüyü neredeyse anında görür; izleyiciyle konuşulan yayınlar için uygundur.
- **Diğer platformlar:** Sunucu yayını YouTube, Twitch gibi platformlara da iletir; yayın programı yalnızca bir kez gönderir.
- **Kayıt ve yedek görüntü:** Her yayın kaydedilebilir, sonradan sayfada izlenir veya indirilir. Yayın programı koparsa
  izleyiciler yedek görüntüyü görür.
- **Ayrı servis:** Videoda ne olursa olsun radyo yayınları sürer.

**İstasyonlar ve dinleyicileri için**

- **Web player:** Her istasyona verilir, siteye yapıştırılmaya hazırdır.
- **Herkese açık sayfa:** İsteyen istasyona verilir; büyük oynatıcı, şarkı kapakları, son çalanlar ve bağlantılar bulunur.
- Çerez kullanılmaz, sayfalar başka şirketlerden hiçbir şey yüklemez. Kapakları kendi sunucun bulur ve iletir.

**İşletenler için**

- **Türkçe ve İngilizce panel:** Sunucu yöneticisi ve istasyon sahibi rolleri, kotalar, iki aşamalı giriş (isteğe bağlı veya zorunlu), işlem kaydı.
- **İstatistik:** Ülke, şehir, ağ, player ve şarkı bazında; dünya haritası, PDF ve CSV raporlarıyla. IP adresi içermez.
- **Şifreli yedek:** Panelden zamanlanır, istersen başka yerdeki bir S3 deposuna da gider.
- **[API](docs/api.md):** Panelin yaptığı her şey için.
- **5651 kaydı:** İsteğe bağlı, şifreli ve zaman damgalı arşiv.

Bilerek konmayanlar: AutoDJ, faturalama, bayi hesabı. Desteklenmeyen: SHOUTcast protokolü.

## Ekran görüntüleri

Panel Türkçe de kullanılır; görüntüler İngilizce arayüzden alındı.

| İstasyon istatistiği | Yayın programına girilecek bilgiler |
|:---:|:---:|
| ![Zaman içinde dinleyici, ülkeler ve şehirler](docs/images/statistics.png) | ![Bağlantı bilgileri ve web player](docs/images/connect.png) |

| İstasyonun herkese açık sayfası | Telefonda |
|:---:|:---:|
| ![Oynatıcı, son çalanlar ve bağlantılar](docs/images/page.png) | <img src="docs/images/page-phone.png" alt="Aynı sayfa telefonda" width="260"> |

| Dinleyiciler nerede |
|:---:|
| ![Dinleyici sayısına göre renklendirilmiş dünya haritası](docs/images/map.png) |

Görüntülerdeki istasyonlar, şarkılar ve sayılar uydurmadır.

## Nasıl çalışır

```mermaid
flowchart LR
    enc["Radyo yayın programları<br>BUTT, Mixxx, Liquidsoap …"] -->|Icecast 2| engine
    cam["Video yayın programları<br>OBS Studio …"] -->|RTMP, SRT| engine
    engine["<b>Motor</b><br>akış, HLS, HTTPS, player"] -->|akış, HLS, WebRTC| lis["Dinleyiciler<br>ve izleyiciler"]
    engine -.-> edge["Kenar sunucular<br>(isteğe bağlı)"] -.-> lis
    you["Yöneticiler ve<br>istasyon sahipleri"] -->|HTTPS| engine
    engine <-->|soket| panel["<b>Panel</b><br>web arayüzü ve API"]
    engine <--> media["<b>Medya</b><br>ffmpeg"]
    engine <--> video["<b>Video</b><br>yanında ffmpeg ile"]
    video -.-> other["YouTube, Twitch …<br>(isteğe bağlı)"]
    panel --> pg[("PostgreSQL<br>ayarlar")]
    panel --> ch[("ClickHouse<br>istatistik")]
    backup["<b>Yedek</b>"] --> pg & ch
    backup -.-> s3[("S3 deposu<br>(isteğe bağlı)")]
```

Motor ve video servisi, Go ile sıfırdan yazılmış programlardır. Panel veya veritabanı dursa da motor yayınları sürdürür; istatistikler
alınana kadar kendi diskinde bekler. Her parça kendi kapsayıcısında, root yetkisi olmadan ve salt okunur dosya sistemiyle
çalışır. Hiçbir kapsayıcının Docker’a erişimi yoktur.

## Ne kadar yük taşır

16 işlemci çekirdekli ve 16 GB bellekli tek bir sanal makinede ölçüldü. Dinleyiciler ve sunucu aynı makinedeydi; yani sonuç
ağ hattını değil, yazılımı gösterir.

| 200 istasyon, 128 kbps ile 10.000 dinleyici, 1 saat | |
|---|---|
| Kopan dinleyici, eksik ses çerçevesi | 0, 0 |
| İşlemci | ortalama 1,5 çekirdek |
| Motorun belleği | 602 MB |
| Yayıncıdan dinleyiciye gecikme | %99’unda 0,53 saniyenin altında |

Yöntem ve kendi sunucunu ölçme: [docs/operations.md](docs/operations.md#load-test) (İngilizce)

Videoda sınırı sunucunun hattı belirler: Her izleyici yayının bit hızı kadar bant genişliği ister.
[Kaç izleyici](docs/video.md#how-many-viewers) (İngilizce)

| Video, aynı bilgisayardaki Chrome’da gecikme, anahtar kare aralığı 2 saniye | |
|---|---|
| WebRTC | 0,2–0,5 sn |
| Düşük gecikmeli HLS | 1,7–1,8 sn |
| HLS | 3,3–3,7 sn |

## Neler denendi

Yazılım yenidir. Önce mevcut sunucunun yanında dene.

| Tek bilgisayarda, kapsayıcılarda denendi | Sonuç |
|---|---|
| BUTT, Mixxx, Liquidsoap, AzuraCast (remote relay) ve ffmpeg ile yayın, Türkçe harfli başlıklar | [çalışıyor](docs/encoders.md#tried-with) |
| Yayıncının düşmesi, yedek dosya, geri dönüş | dinleyiciler bağlı kalıyor |
| 200 HTTPS dinleyici varken sertifika yenileme (deneme sertifikasıyla) | kesinti yok |
| Player: Chrome’da akış ve HLS ile MP3 ve AAC; Firefox ve WebKit’te (Safari’nin motoru) MP3 | çalışıyor |
| Chrome’da Ogg Vorbis, Opus, FLAC ve Ogg içinde FLAC; Firefox ve WebKit’te Opus ve FLAC | çalışıyor |
| Şifreli yedeğin bir S3 deposuna (versitygw) gönderilmesi ve yeni bir kuruluma geri yüklenmesi | içerik aynı |
| Tarayıcı dinlerken kenar sunucunun durması | başka sunucuya geçiyor |
| ffmpeg ile RTMP, RTMPS ve SRT üzerinden video; Chrome’da HLS ve WebRTC, Firefox’ta HLS | çalışıyor |
| Videonun kaydı ve sonradan izlenmesi, küçük kaliteler, yedek görüntü, ikinci bir RTMP sunucusuna iletme | çalışıyor |

**Henüz denenmedi:** yayın programı olarak rootStation Studio, ticari S3 sağlayıcıları, çok büyük yedekler,
arm64 donanım (imajlar öykünücüde açılıyor), farklı veri merkezlerindeki sunucular. Videoda: OBS Studio’nun kendisi, iPhone
ve Safari, gerçek YouTube, Twitch ve Facebook, Firefox’ta ve internet üzerinden WebRTC. Deneyenlerin bildirimi işe yarar.

## Belgeler

| | |
|---|---|
| [Kurulum](docs/install.md) (İngilizce) | Gerekenler, ilk açılış, güncelleme, kaldırma |
| [Yayın programları](docs/encoders.md) (İngilizce) | BUTT, Mixxx, Liquidsoap, AzuraCast, rootStation |
| [Video istasyonları](docs/video.md) (İngilizce) | OBS Studio ayarları, gecikme, bant genişliği |
| [İşletme](docs/operations.md) (İngilizce) | Yedekleme ve geri yükleme, ayarlar, izleme, çok dinleyici |
| [Birden çok sunucu](docs/cluster.md) (İngilizce) | Ana ve kenar sunucular |
| [API](docs/api.md) (İngilizce) | Kendi programların için |
| [Güvenlik](docs/security.md) (İngilizce) | Neyin nasıl korunduğu, sorun bildirme |
| [Kişisel veri](docs/privacy.md) (İngilizce) | Neyin ne kadar saklandığı |
| [5651 kaydı](docs/5651.md) | Türkiye’deki yer sağlayıcılar için |
| Şablonlar | [Aydınlatma metni](docs/templates/aydinlatma-metni.tr.md), [veri işleme sözleşmesi](docs/templates/veri-isleme-sozlesmesi.tr.md), [işleme envanteri](docs/templates/isleme-envanteri.tr.md) |
| [Katkı](CONTRIBUTING.md) (İngilizce) | Kodun düzeni, testlerin çalıştırılması |

## Lisans

[rootStation Topluluk Lisansı](LICENSE.tr.md). Kaynak kodu herkese açıktır; ancak değiştirilmiş sürümlerin kullanımını
sınırladığı için OSI’nin tanımladığı anlamda “açık kaynak” lisansı değildir.

| | Değiştirilmemiş | Senin veya başkasının değiştirdiği |
|---|:---:|:---:|
| Kişisel kullanım, hobi, eğitim, araştırma | ✅ | ✅ |
| Ticari kullanım: kendi radyon, işletmen, müşterilere barındırma | ✅ | ❌ |
| Aynı lisansla başkasına verme | ✅ | ✅ ticari olmayan amaçla |
| Satma veya ticari hizmet olarak sunma | ✅ | ❌ |

Ayarlar, logolar, renkler, kendi ana sayfan ve API kullanan programlar değişiklik sayılmaz.
Değiştirilmiş sürüm için ticari lisans: [destek@rootstation.com](mailto:destek@rootstation.com).
Bağlayıcı olan yalnızca İngilizce [LICENSE](LICENSE) metnidir.

Başkalarına ait yazılımlar kendi lisanslarını korur; metinleri her imajda `/THIRD_PARTY_LICENSES` dosyasındadır. Medya imajında
Alpine Linux’un ffmpeg paketi de vardır. PostgreSQL ve ClickHouse kendi değiştirilmemiş imajlarında çalışır. GeoLite
veritabanları dâhil değildir; her kurulum onları kendi MaxMind hesabıyla indirir.

---

<div align="center">

FM ve internet radyoları için yayın otomasyonu [rootStation Studio](https://rootstation.com)’yu yapanlardan.

</div>
