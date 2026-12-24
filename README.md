# Tlačiareň

Jednoduchý lokálny ovládač pre Epson L3270 Series cez Wi‑Fi: stráži spojenie, pomôže s pripojením, tlačí, skenuje a kopíruje.

- Stiahnutie: priečinok `docs/` (Windows 10+, macOS 13+)
- Telefóny otvoria aplikáciu cez QR kód v časti Spojenie, kým beží na počítači
- Nič neposiela na internet. Je dostupná zariadeniam na domácej sieti, bez hesla. Len pre jeden počítač: `Tlaciaren -local`

## Zostavenie

`go build -o tlaciaren .` (Go 1.23+)

## Protokoly

Tlač: ESC/P-R 360 dpi cez IPP, záloha port 9100. Sken: ESC/I-2 na porte 1865, záloha eSCL a WSD.

Použité knižnice: PDF.js (Apache 2.0), qrcode-generator (MIT), písmo Barlow Condensed (OFL).
