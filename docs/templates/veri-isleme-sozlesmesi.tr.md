# Veri işleme sözleşmesi

> Şablon. İstasyonun veri sorumlusu, barındırma şirketinin veri işleyen olduğu durum için hazırlandı. Rolleri kendi
> sözleşmene göre belirle.

**Veri sorumlusu:** [İSTASYON], [ADRES]
**Veri işleyen:** [BARINDIRMA ŞİRKETİ], [ADRES]
**Tarih:** [ ]

## 1. Konu ve süre

İşleyen, sorumlunun radyo yayınını dinleyicilere ulaştırır ve dinleme istatistiği üretir. Sözleşme, [HİZMET SÖZLEŞMESİ]
sürdüğü sürece geçerlidir.

## 2. İşlenen veriler

| | |
|---|---|
| İlgili kişiler | Dinleyiciler, istasyonun panel kullanıcıları |
| Veri türleri | IP adresi ve port, bağlantı zamanı, istenen adres, veri miktarı; ülke, yaklaşık şehir, internet sağlayıcı, player ve cihaz türü, süre; panel kullanıcısının e-posta adresi ve adı |
| Amaç | Yayının iletimi, istatistik, güvenlik |
| Süreler | Tam IP [7] gün, oturum kaydı [90] gün, işlem kaydı [365] gün |

[5651 sayılı Kanun kapsamındaki kayıtları işleyen, kendi yasal yükümlülüğü için ayrı bir veri sorumlusu olarak tutar.]

## 3. İşleyenin yükümlülükleri

İşleyen

1. verileri yalnızca sorumlunun yazılı talimatına göre işler,
2. verilere erişen çalışanlarını gizlilikle yükümlü tutar,
3. ek 1’deki güvenlik önlemlerini uygular,
4. ek 2’de yazmayan bir alt işleyeni sorumluya [30] gün önceden bildirmeden kullanmaz,
5. ilgili kişilerin başvurularında sorumluya yardım eder,
6. bir veri ihlalini öğrendikten sonra gecikmeden, en geç [48] saat içinde bildirir,
7. sözleşme bitince verileri [30] gün içinde siler veya geri verir; yasal saklama yükümlülükleri saklıdır,
8. bu yükümlülüklere uyduğunu göstermek için gereken bilgiyi verir ve denetime izin verir.

## Ek 1: Güvenlik önlemleri

- Şifreler özetlenerek saklanır, panelde iki aşamalı giriş bulunur, hatalı denemeler sınırlanır.
- Tam IP adresini yalnızca sunucu yöneticisi görür; her görüntüleme kayda geçer. İstatistikte IP adresi bulunmaz.
- Panel yalnızca HTTPS ile açılır. Sunucular arasındaki bağlantılar şifrelidir.
- Süresi dolan veriler her gün kendiliğinden silinir.
- [Yedekleme: sıklık, şifreleme, saklama yeri, süre]
- [Veri merkezinin önlemleri]
- [Güncelleme ve yama düzeni]

## Ek 2: Alt işleyenler

| Şirket | Görevi | Yer |
|---|---|---|
| [VERİ MERKEZİ] | Sunucu | [ÜLKE] |
| [ ] | | |

[İMZALAR]
