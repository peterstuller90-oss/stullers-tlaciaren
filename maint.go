package main

// Údržba hlavy – poradie príkazov podľa epsMakeMainteCmd v zdroji Epson ESC/P-R.
const (
	exitPacket  = "\x00\x00\x00\x1b\x01@EJL 1284.4\n@EJL     \n"
	enterRemote = "\x1b(R\x08\x00\x00REMOTE1"
	exitRemote  = "\x1b\x00\x00\x00"
	remoteTI    = "TI\x08\x00\x00\x07\x6c\x01\x01\x01\x01\x01"
	jobEnd      = "\x1b@\x1b@" + enterRemote + "JE\x01\x00\x00" + exitRemote
)

var maintenance = map[string]string{
	"nozzle": exitPacket + "\x1b@\x1b@" + enterRemote + remoteTI + "JS\x04\x00\x00\x00\x00\x00" + "PP\x03\x00\x00\x01\xfe" +
		"EX\x08\x00\x00\x00\x00\x00\x33\xff\x01\x00" + "NC\x02\x00\x00\x00" + exitRemote + "\r\n\r\n" +
		enterRemote + "VI\x02\x00\x00\x00" + "LD\x00\x00" + exitRemote + "\x0c" + jobEnd,
	"clean": exitPacket + "\x1b@\x1b@" + enterRemote + remoteTI + "CH\x02\x00\x00\x00" + exitRemote + jobEnd,
}
