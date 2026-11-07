package controller

import "encoding/json"

// Inform is the subset of a device inform payload ap-coordinator-lite uses. Field
// names are the AP's (verified against firmware 8.7.11 mca-dump and live
// informs; see docs/protocol.md). Everything else stays in the raw JSON.
type Inform struct {
	MAC                 string `json:"mac"`
	IP                  string `json:"ip"`
	Model               string `json:"model"`
	ModelDisplay        string `json:"model_display"`
	Version             string `json:"version"`
	Hostname            string `json:"hostname"`
	Serial              string `json:"serial"`
	Uptime              int64  `json:"uptime"`
	CfgVersion          string `json:"cfgversion"`
	CfgVersionEffective string `json:"cfgversion_effective"`
	Default             bool   `json:"default"`
	State               int    `json:"state"`
	InformURL           string `json:"inform_url"`
	Time                int64  `json:"time"`
	Satisfaction        int    `json:"satisfaction"`

	InformAsNotif bool            `json:"inform_as_notif"`
	NotifReason   string          `json:"notif_reason"`
	NotifPayload  json.RawMessage `json:"notif_payload"`

	SysStats         *SysStats    `json:"sys_stats"`
	SystemStats      *SystemStats `json:"system-stats"`
	IfTable          []IfEntry    `json:"if_table"`
	RadioTable       []Radio      `json:"radio_table"`
	ScanRadioTable   []ScanRadio  `json:"scan_radio_table"`
	SpectrumScanning bool         `json:"spectrum_scanning"`
	// Present (true) only while a quick scan runs (docs/protocol.md §13).
	QuickScanScanning bool  `json:"quickscan_scanning"`
	VapTable          []VAP `json:"vap_table"`
	Temperatures      []struct {
		Name  string  `json:"name"`
		Value float64 `json:"value"`
	} `json:"temperatures"`
}

// IsFull reports whether this is a periodic stats inform (with vap_table)
// rather than an event notification.
func (i *Inform) IsFull() bool { return !i.InformAsNotif && i.VapTable != nil }

type SysStats struct {
	MemTotal int64 `json:"mem_total"`
	MemUsed  int64 `json:"mem_used"`
}

type SystemStats struct {
	CPU    json.Number `json:"cpu"`
	Mem    json.Number `json:"mem"`
	Uptime json.Number `json:"uptime"`
}

type IfEntry struct {
	Name    string `json:"name"`
	Up      bool   `json:"up"`
	Speed   int    `json:"speed"`
	RxBytes int64  `json:"rx_bytes"`
	TxBytes int64  `json:"tx_bytes"`
}

type Radio struct {
	Name     string `json:"name"`  // wifi0, wifi1, wifi2
	Radio    string `json:"radio"` // ng, na, 6e
	NSS      int    `json:"nss"`
	MaxTx    int    `json:"max_txpower"`
	AthStats struct {
		CUTotal    int `json:"cu_total"`
		CUSelfTx   int `json:"cu_self_tx"`
		CUSelfRx   int `json:"cu_self_rx"`
		CUInterf   int `json:"cu_interf"`
		NoiseFloor int `json:"noise_floor"`
	} `json:"athstats"`
	// Per-channel survey from the last RF scan; SpectrumTableTime is its
	// age in seconds (not an uptime). docs/rf.md.
	SpectrumTable     []SpectrumEntry `json:"spectrum_table"`
	SpectrumTableTime int64           `json:"spectrum_table_time"`
	ScanTable         []ScanEntry     `json:"scan_table"` // BSSs this serving radio hears
}

type SpectrumEntry struct {
	Channel      int `json:"channel"`
	Width        int `json:"width"`
	Utilization  int `json:"utilization"`
	Interference int `json:"interference"`
}

// ScanEntry is a neighbouring BSS (radio_table[].scan_table and the
// dedicated scan radio's scan_radio_table[].scan_table).
type ScanEntry struct {
	BSSID    string `json:"bssid"`
	ESSID    string `json:"essid"`
	Band     string `json:"band"`
	Channel  int    `json:"channel"`
	BW       int    `json:"bw"`
	Signal   int    `json:"signal"` // dBm
	Security string `json:"security"`
	IsUniFi  bool   `json:"is_unifi"`
	Age      int    `json:"age"`
}

type ScanRadio struct {
	Name      string      `json:"name"` // wifi3
	ScanTable []ScanEntry `json:"scan_table"`
}

type VAP struct {
	Name         string    `json:"name"` // wifi1ap7
	ESSID        string    `json:"essid"`
	BSSID        string    `json:"bssid"`
	Radio        string    `json:"radio"` // ng / na / 6e / scan
	RadioName    string    `json:"radio_name"`
	Channel      int       `json:"channel"`
	BW           int       `json:"bw"`
	TxPower      int       `json:"tx_power"`
	NumSta       int       `json:"num_sta"`
	Usage        string    `json:"usage"`
	Up           bool      `json:"up"`
	Satisfaction int       `json:"satisfaction"`
	TxPackets    int64     `json:"tx_packets"`
	TxRetries    int64     `json:"tx_retries"`
	TxBytes      int64     `json:"tx_bytes"`
	RxBytes      int64     `json:"rx_bytes"`
	StaTable     []Station `json:"sta_table"`
}

type Station struct {
	MAC            string `json:"mac"`
	Hostname       string `json:"hostname"`
	IP             string `json:"ip"`
	Signal         int    `json:"signal"`
	Noise          int    `json:"noise"`
	RSSI           int    `json:"rssi"`
	TxRate         int    `json:"tx_rate"` // kbps
	RxRate         int    `json:"rx_rate"`
	TxBytes        int64  `json:"tx_bytes"`
	RxBytes        int64  `json:"rx_bytes"`
	TxPackets      int64  `json:"tx_packets"`
	TxRetries      int64  `json:"tx_retries"`
	WifiTxAttempts int64  `json:"wifi_tx_attempts"`
	WifiTxDropped  int64  `json:"wifi_tx_dropped"`
	Uptime         int64  `json:"uptime"` // seconds associated
	NSS            int    `json:"nss"`
	ChWidth        int    `json:"chwidth"`
	Is11ax         bool   `json:"is_11ax"`
	Is11be         bool   `json:"is_11be"`
	IsMLO          bool   `json:"is_mlo"`
	Is11r          bool   `json:"is_11r"`
	Satisfaction   int    `json:"satisfaction"`
	SatReason      int    `json:"satisfaction_reason"`
	Authorized     bool   `json:"authorized"`
	VLAN           int    `json:"vlan_id"`
}

// Notif is a STA_ASSOC_TRACKER event notification. The AP sends every value
// as a string.
type Notif map[string]any

func (n Notif) S(k string) string {
	if v, ok := n[k].(string); ok {
		return v
	}
	return ""
}
