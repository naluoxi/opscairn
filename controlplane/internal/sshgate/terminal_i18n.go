package sshgate

import (
	"strings"
)

const defaultTermLocale = "en-US"

type termCaps struct {
	color bool
	utf8  bool
}

type termMessages struct {
	Locale          string
	AuthPublicKey   string
	AuthPassword    string
	AuthCertificate string
	TargetCount     string // fmt: count
	TOTPWarning     string
	BoxTitle        string
	ColRoute        string
	ColHost         string
	ColChannel      string
	ColStatus       string
	StatusOnline    string
	StatusOffline   string
	StatusSSH       string
	StatusUnavail   string
	StatusUnknown   string
	PageRange       string // fmt: start, end, total
	EmptyFiltered   string
	EmptyTargets    string
	HintNormal      string
	HintFilter      string
	HintCommand     string
	HintHelp        string
	HelpTitle       string
	DirectPrompt    string
	MsgOffline      string
	MsgUnavailable  string
	MsgInvalidRoute string
	MsgAmbiguous    string
	MsgRefreshed    string
	MsgRefreshFail  string
	MsgAccessChg    string
	MsgUnknownCmd   string // fmt: cmd
	MsgLangUsage    string
	MsgLangChanged  string // fmt: locale
	ConnectedLine   string // fmt: route, host, channel
	ErrOpenTerminal string
}

var termLocales = map[string]termMessages{
	"en-US": {
		Locale:          "en-US",
		AuthPublicKey:   "publickey",
		AuthPassword:    "password",
		AuthCertificate: "certificate",
		TargetCount:     "%d targets",
		TOTPWarning:     "WARNING: TOTP is disabled. Exposing SSH to the public internet without TOTP is dangerous — enable TOTP in Account Security.",
		BoxTitle:        "Select connection",
		ColRoute:        "ROUTE",
		ColHost:         "HOST",
		ColChannel:      "CHANNEL",
		ColStatus:       "STATUS",
		StatusOnline:    "online",
		StatusOffline:   "offline",
		StatusSSH:       "ssh",
		StatusUnavail:   "unavailable",
		StatusUnknown:   "unknown",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "No matching connections.",
		EmptyTargets:    "No available connections.",
		HintNormal:      "j/k ↑/↓ move · Enter connect · / filter · : cmd · r refresh · q quit",
		HintFilter:      "Type to filter · Enter keep · Esc clear · ↑/↓ move · Ctrl+C quit",
		HintCommand:     "Enter run · Tab complete · Ctrl+U clear · Esc cancel",
		HintHelp:        "Press Esc, q, or Enter to return",
		HelpTitle:       "Keybindings & Commands",
		DirectPrompt:    "Route: %s",
		MsgOffline:      "Channel is offline — press r to refresh or choose another target.",
		MsgUnavailable:  "Channel is unavailable — choose another target or press r to refresh.",
		MsgInvalidRoute: "Select one listed connection.",
		MsgAmbiguous:    "Multiple connections matched. Specify route number.",
		MsgRefreshed:    "List refreshed.",
		MsgRefreshFail:  "Refresh failed. Try again.",
		MsgAccessChg:    "Access changed. List refreshed.",
		MsgUnknownCmd:   "Unknown command: :%s (try :help)",
		MsgLangUsage:    "Usage: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "Language: %s",
		ConnectedLine:   "Connected via OpsCairn · %s %s (%s)",
		ErrOpenTerminal: "Cannot open the selected terminal. Check access and connection status.",
	},
	"zh-CN": {
		Locale:          "zh-CN",
		AuthPublicKey:   "公钥认证",
		AuthPassword:    "密码认证",
		AuthCertificate: "临时证书",
		TargetCount:     "%d 个可用通道",
		TOTPWarning:     "当前账号未启用 TOTP，将 SSH 服务暴露到公网存在风险，请在「账号安全」中开启。",
		BoxTitle:        "选择连接",
		ColRoute:        "编号",
		ColHost:         "主机",
		ColChannel:      "通道",
		ColStatus:       "状态",
		StatusOnline:    "在线",
		StatusOffline:   "离线",
		StatusSSH:       "SSH",
		StatusUnavail:   "不可用",
		StatusUnknown:   "未知",
		PageRange:       "第 %d-%d / %d 项",
		EmptyFiltered:   "没有匹配的连接。",
		EmptyTargets:    "暂无可用连接。",
		HintNormal:      "j/k ↑/↓ 移动 · Enter 连接 · / 筛选 · : 命令 · r 刷新 · q 退出",
		HintFilter:      "输入筛选 · Enter 保留 · Esc 清空 · ↑/↓ 移动 · Ctrl+C 退出",
		HintCommand:     "Enter 执行 · Tab 补全 · Ctrl+U 清空 · Esc 取消",
		HintHelp:        "按 Esc、q 或 Enter 返回列表",
		HelpTitle:       "快捷键与命令",
		DirectPrompt:    "编号: %s",
		MsgOffline:      "当前通道离线，请按 r 刷新或选择其他通道。",
		MsgUnavailable:  "当前通道不可用，请选择其他通道或按 r 刷新。",
		MsgInvalidRoute: "请输入列表中的单个连接编号。",
		MsgAmbiguous:    "匹配到多个连接，请指定完整编号。",
		MsgRefreshed:    "列表已刷新。",
		MsgRefreshFail:  "刷新失败，请重试。",
		MsgAccessChg:    "访问权限已变化，列表已刷新。",
		MsgUnknownCmd:   "未知命令: :%s（输入 :help 查看）",
		MsgLangUsage:    "用法: :lang zh|zh-TW|en|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "已切换语言: %s",
		ConnectedLine:   "已通过 OpsCairn 连接 · %s %s (%s)",
		ErrOpenTerminal: "无法打开所选终端，请检查权限与连接状态。",
	},
	"zh-TW": {
		Locale:          "zh-TW",
		AuthPublicKey:   "金鑰驗證",
		AuthPassword:    "密碼驗證",
		AuthCertificate: "臨時憑證",
		TargetCount:     "%d 個可用通道",
		TOTPWarning:     "目前帳號未啟用 TOTP，將 SSH 服務暴露於公網存在風險，請在「帳號安全」中開啟。",
		BoxTitle:        "選擇連線",
		ColRoute:        "編號",
		ColHost:         "主機",
		ColChannel:      "通道",
		ColStatus:       "狀態",
		StatusOnline:    "在線",
		StatusOffline:   "離線",
		StatusSSH:       "SSH",
		StatusUnavail:   "不可用",
		StatusUnknown:   "未知",
		PageRange:       "第 %d-%d / %d 項",
		EmptyFiltered:   "沒有符合的連線。",
		EmptyTargets:    "暫無可用連線。",
		HintNormal:      "j/k ↑/↓ 移動 · Enter 連線 · / 篩選 · : 命令 · r 重新整理 · q 離開",
		HintFilter:      "輸入篩選 · Enter 保留 · Esc 清除 · ↑/↓ 移動 · Ctrl+C 離開",
		HintCommand:     "Enter 執行 · Tab 補全 · Ctrl+U 清除 · Esc 取消",
		HintHelp:        "按 Esc、q 或 Enter 返回清單",
		HelpTitle:       "快捷鍵與命令",
		DirectPrompt:    "編號: %s",
		MsgOffline:      "目前通道離線，請按 r 重新整理或選擇其他通道。",
		MsgUnavailable:  "目前通道不可用，請選擇其他通道或按 r 重新整理。",
		MsgInvalidRoute: "請輸入清單中的單一連線編號。",
		MsgAmbiguous:    "符合多個連線，請指定完整編號。",
		MsgRefreshed:    "清單已重新整理。",
		MsgRefreshFail:  "重新整理失敗，請重試。",
		MsgAccessChg:    "存取權限已變更，清單已重新整理。",
		MsgUnknownCmd:   "未知命令: :%s（輸入 :help 查看）",
		MsgLangUsage:    "用法: :lang zh|zh-TW|en|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "已切換語言: %s",
		ConnectedLine:   "已透過 OpsCairn 連線 · %s %s (%s)",
		ErrOpenTerminal: "無法開啟所選終端機，請檢查權限與連線狀態。",
	},
	"ja-JP": {
		Locale:          "ja-JP",
		AuthPublicKey:   "公開鍵認証",
		AuthPassword:    "パスワード認証",
		AuthCertificate: "一時証明書",
		TargetCount:     "%d 件の接続",
		TOTPWarning:     "このアカウントでは TOTP が無効です。公開インターネットへの SSH 露出は危険です。「アカウントセキュリティ」で有効にしてください。",
		BoxTitle:        "接続を選択",
		ColRoute:        "番号",
		ColHost:         "ホスト",
		ColChannel:      "チャネル",
		ColStatus:       "状態",
		StatusOnline:    "オンライン",
		StatusOffline:   "オフライン",
		StatusSSH:       "SSH",
		StatusUnavail:   "利用不可",
		StatusUnknown:   "不明",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "一致する接続がありません。",
		EmptyTargets:    "利用可能な接続がありません。",
		HintNormal:      "j/k ↑/↓ 移動 · Enter 接続 · / 絞込 · : コマンド · r 更新 · q 終了",
		HintFilter:      "入力して絞込 · Enter 維持 · Esc クリア · ↑/↓ 移動 · Ctrl+C 終了",
		HintCommand:     "Enter 実行 · Tab 補完 · Ctrl+U クリア · Esc 取消",
		HintHelp:        "Esc / q / Enter で一覧に戻る",
		HelpTitle:       "キー操作とコマンド",
		DirectPrompt:    "番号: %s",
		MsgOffline:      "このチャネルはオフラインです。r で更新するか別の接続を選んでください。",
		MsgUnavailable:  "このチャネルは利用できません。別の接続を選ぶか r で更新してください。",
		MsgInvalidRoute: "一覧にある単一の接続番号を指定してください。",
		MsgAmbiguous:    "複数の接続に一致しました。番号を指定してください。",
		MsgRefreshed:    "一覧を更新しました。",
		MsgRefreshFail:  "更新に失敗しました。再試行してください。",
		MsgAccessChg:    "アクセス権が変更されました。一覧を更新しました。",
		MsgUnknownCmd:   "不明なコマンド: :%s（:help で確認）",
		MsgLangUsage:    "用法: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "言語を切り替えました: %s",
		ConnectedLine:   "OpsCairn 経由で接続 · %s %s (%s)",
		ErrOpenTerminal: "選択した端末を開けません。権限と接続状態を確認してください。",
	},
	"ko-KR": {
		Locale:          "ko-KR",
		AuthPublicKey:   "공개 키 인증",
		AuthPassword:    "비밀번호 인증",
		AuthCertificate: "임시 인증서",
		TargetCount:     "연결 %d개",
		TOTPWarning:     "이 계정은 TOTP가 비활성화되어 있습니다. TOTP 없이 SSH를 공용 인터넷에 노출하는 것은 위험합니다. 계정 보안에서 활성화하세요.",
		BoxTitle:        "연결 선택",
		ColRoute:        "번호",
		ColHost:         "호스트",
		ColChannel:      "채널",
		ColStatus:       "상태",
		StatusOnline:    "온라인",
		StatusOffline:   "오프라인",
		StatusSSH:       "SSH",
		StatusUnavail:   "사용 불가",
		StatusUnknown:   "알 수 없음",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "일치하는 연결이 없습니다.",
		EmptyTargets:    "사용 가능한 연결이 없습니다.",
		HintNormal:      "j/k ↑/↓ 이동 · Enter 연결 · / 필터 · : 명령 · r 새로고침 · q 종료",
		HintFilter:      "입력하여 필터 · Enter 유지 · Esc 지우기 · ↑/↓ 이동 · Ctrl+C 종료",
		HintCommand:     "Enter 실행 · Tab 완성 · Ctrl+U 지우기 · Esc 취소",
		HintHelp:        "Esc, q 또는 Enter를 눌러 목록으로 돌아가기",
		HelpTitle:       "단축키 및 명령",
		DirectPrompt:    "번호: %s",
		MsgOffline:      "채널이 오프라인입니다. r로 새로고침하거나 다른 대상을 선택하세요.",
		MsgUnavailable:  "채널을 사용할 수 없습니다. 다른 대상을 선택하거나 r로 새로고침하세요.",
		MsgInvalidRoute: "목록에 있는 단일 연결 번호를 선택하세요.",
		MsgAmbiguous:    "여러 연결이 일치합니다. 번호를 지정하세요.",
		MsgRefreshed:    "목록을 새로고침했습니다.",
		MsgRefreshFail:  "새로고침에 실패했습니다. 다시 시도하세요.",
		MsgAccessChg:    "접근 권한이 변경되었습니다. 목록을 새로고침했습니다.",
		MsgUnknownCmd:   "알 수 없는 명령: :%s (:help 참고)",
		MsgLangUsage:    "사용법: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "언어 변경됨: %s",
		ConnectedLine:   "OpsCairn으로 연결됨 · %s %s (%s)",
		ErrOpenTerminal: "선택한 터미널을 열 수 없습니다. 권한과 연결 상태를 확인하세요.",
	},
	"es-ES": {
		Locale:          "es-ES",
		AuthPublicKey:   "clave pública",
		AuthPassword:    "contraseña",
		AuthCertificate: "certificado",
		TargetCount:     "%d destinos",
		TOTPWarning:     "AVISO: TOTP está desactivado en esta cuenta. Exponer SSH a Internet sin TOTP es peligroso; actívalo en Seguridad de la cuenta.",
		BoxTitle:        "Seleccionar conexión",
		ColRoute:        "RUTA",
		ColHost:         "HOST",
		ColChannel:      "CANAL",
		ColStatus:       "ESTADO",
		StatusOnline:    "en línea",
		StatusOffline:   "desconectado",
		StatusSSH:       "ssh",
		StatusUnavail:   "no disponible",
		StatusUnknown:   "desconocido",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "Sin conexiones coincidentes.",
		EmptyTargets:    "Sin conexiones disponibles.",
		HintNormal:      "j/k ↑/↓ mover · Enter conectar · / filtrar · : comando · r act. · q salir",
		HintFilter:      "Escribe para filtrar · Enter mantener · Esc limpiar · ↑/↓ mover · Ctrl+C salir",
		HintCommand:     "Enter ejecutar · Tab completar · Ctrl+U limpiar · Esc cancelar",
		HintHelp:        "Pulsa Esc, q o Enter para volver",
		HelpTitle:       "Teclas y comandos",
		DirectPrompt:    "Ruta: %s",
		MsgOffline:      "El canal está desconectado. Pulsa r para actualizar o elige otro destino.",
		MsgUnavailable:  "El canal no está disponible. Elige otro destino o pulsa r para actualizar.",
		MsgInvalidRoute: "Selecciona una sola conexión de la lista.",
		MsgAmbiguous:    "Varias conexiones coinciden. Indica el número de ruta.",
		MsgRefreshed:    "Lista actualizada.",
		MsgRefreshFail:  "Error al actualizar. Inténtalo de nuevo.",
		MsgAccessChg:    "El acceso cambió. Lista actualizada.",
		MsgUnknownCmd:   "Comando desconocido: :%s (prueba :help)",
		MsgLangUsage:    "Uso: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "Idioma: %s",
		ConnectedLine:   "Conectado mediante OpsCairn · %s %s (%s)",
		ErrOpenTerminal: "No se puede abrir la terminal seleccionada. Comprueba el acceso y el estado.",
	},
	"pt-BR": {
		Locale:          "pt-BR",
		AuthPublicKey:   "chave pública",
		AuthPassword:    "senha",
		AuthCertificate: "certificado",
		TargetCount:     "%d destinos",
		TOTPWarning:     "AVISO: o TOTP está desativado nesta conta. Expor o SSH à internet sem TOTP é perigoso; ative em Segurança da conta.",
		BoxTitle:        "Selecionar conexão",
		ColRoute:        "ROTA",
		ColHost:         "HOST",
		ColChannel:      "CANAL",
		ColStatus:       "STATUS",
		StatusOnline:    "online",
		StatusOffline:   "offline",
		StatusSSH:       "ssh",
		StatusUnavail:   "indisponível",
		StatusUnknown:   "desconhecido",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "Nenhuma conexão encontrada.",
		EmptyTargets:    "Nenhuma conexão disponível.",
		HintNormal:      "j/k ↑/↓ mover · Enter conectar · / filtrar · : cmd · r atual. · q sair",
		HintFilter:      "Digite para filtrar · Enter manter · Esc limpar · ↑/↓ mover · Ctrl+C sair",
		HintCommand:     "Enter executar · Tab completar · Ctrl+U limpar · Esc cancelar",
		HintHelp:        "Pressione Esc, q ou Enter para voltar",
		HelpTitle:       "Atalhos e comandos",
		DirectPrompt:    "Rota: %s",
		MsgOffline:      "Canal offline. Pressione r para atualizar ou escolha outro destino.",
		MsgUnavailable:  "Canal indisponível. Escolha outro destino ou pressione r para atualizar.",
		MsgInvalidRoute: "Selecione uma única conexão da lista.",
		MsgAmbiguous:    "Várias conexões correspondem. Informe o número da rota.",
		MsgRefreshed:    "Lista atualizada.",
		MsgRefreshFail:  "Falha ao atualizar. Tente novamente.",
		MsgAccessChg:    "Acesso alterado. Lista atualizada.",
		MsgUnknownCmd:   "Comando desconhecido: :%s (tente :help)",
		MsgLangUsage:    "Uso: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "Idioma: %s",
		ConnectedLine:   "Conectado via OpsCairn · %s %s (%s)",
		ErrOpenTerminal: "Não foi possível abrir o terminal selecionado. Verifique o acesso e o status.",
	},
	"fr-FR": {
		Locale:          "fr-FR",
		AuthPublicKey:   "clé publique",
		AuthPassword:    "mot de passe",
		AuthCertificate: "certificat",
		TargetCount:     "%d cibles",
		TOTPWarning:     "AVERTISSEMENT : le TOTP est désactivé sur ce compte. Exposer SSH sur Internet sans TOTP est risqué ; activez-le dans Sécurité du compte.",
		BoxTitle:        "Choisir une connexion",
		ColRoute:        "ROUTE",
		ColHost:         "HÔTE",
		ColChannel:      "CANAL",
		ColStatus:       "STATUT",
		StatusOnline:    "en ligne",
		StatusOffline:   "hors ligne",
		StatusSSH:       "ssh",
		StatusUnavail:   "indisponible",
		StatusUnknown:   "inconnu",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "Aucune connexion correspondante.",
		EmptyTargets:    "Aucune connexion disponible.",
		HintNormal:      "j/k ↑/↓ déplacer · Entrée ouvrir · / filtrer · : cmd · r act. · q quitter",
		HintFilter:      "Saisir pour filtrer · Entrée garder · Échap effacer · ↑/↓ déplacer · Ctrl+C quitter",
		HintCommand:     "Entrée exécuter · Tab compléter · Ctrl+U effacer · Échap annuler",
		HintHelp:        "Appuyez sur Échap, q ou Entrée pour revenir",
		HelpTitle:       "Raccourcis et commandes",
		DirectPrompt:    "Route : %s",
		MsgOffline:      "Canal hors ligne. Appuyez sur r pour actualiser ou choisissez une autre cible.",
		MsgUnavailable:  "Canal indisponible. Choisissez une autre cible ou appuyez sur r pour actualiser.",
		MsgInvalidRoute: "Sélectionnez une seule connexion de la liste.",
		MsgAmbiguous:    "Plusieurs connexions correspondent. Précisez le numéro.",
		MsgRefreshed:    "Liste actualisée.",
		MsgRefreshFail:  "Échec de l’actualisation. Réessayez.",
		MsgAccessChg:    "Accès modifié. Liste actualisée.",
		MsgUnknownCmd:   "Commande inconnue : :%s (tapez :help)",
		MsgLangUsage:    "Usage : :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "Langue : %s",
		ConnectedLine:   "Connecté via OpsCairn · %s %s (%s)",
		ErrOpenTerminal: "Impossible d’ouvrir le terminal sélectionné. Vérifiez l’accès et le statut.",
	},
	"de-DE": {
		Locale:          "de-DE",
		AuthPublicKey:   "Public Key",
		AuthPassword:    "Passwort",
		AuthCertificate: "Zertifikat",
		TargetCount:     "%d Ziele",
		TOTPWarning:     "WARNUNG: TOTP ist für dieses Konto deaktiviert. SSH ohne TOTP im Internet freizugeben ist gefährlich — aktiviere TOTP unter Kontosicherheit.",
		BoxTitle:        "Verbindung wählen",
		ColRoute:        "ROUTE",
		ColHost:         "HOST",
		ColChannel:      "KANAL",
		ColStatus:       "STATUS",
		StatusOnline:    "online",
		StatusOffline:   "offline",
		StatusSSH:       "ssh",
		StatusUnavail:   "nicht verf.",
		StatusUnknown:   "unbekannt",
		PageRange:       "%d-%d / %d",
		EmptyFiltered:   "Keine passenden Verbindungen.",
		EmptyTargets:    "Keine verfügbaren Verbindungen.",
		HintNormal:      "j/k ↑/↓ bewegen · Enter öffnen · / filtern · : cmd · r akt. · q beenden",
		HintFilter:      "Tippen zum Filtern · Enter behalten · Esc löschen · ↑/↓ bewegen · Ctrl+C beenden",
		HintCommand:     "Enter ausführen · Tab ergänzen · Ctrl+U leeren · Esc abbrechen",
		HintHelp:        "Esc, q oder Enter zum Zurückkehren",
		HelpTitle:       "Tasten & Befehle",
		DirectPrompt:    "Route: %s",
		MsgOffline:      "Kanal ist offline — r zum Aktualisieren oder anderes Ziel wählen.",
		MsgUnavailable:  "Kanal nicht verfügbar — anderes Ziel wählen oder r zum Aktualisieren.",
		MsgInvalidRoute: "Bitte genau eine gelistete Verbindung wählen.",
		MsgAmbiguous:    "Mehrere Treffer. Bitte Routennummer angeben.",
		MsgRefreshed:    "Liste aktualisiert.",
		MsgRefreshFail:  "Aktualisierung fehlgeschlagen. Erneut versuchen.",
		MsgAccessChg:    "Zugriff geändert. Liste aktualisiert.",
		MsgUnknownCmd:   "Unbekannter Befehl: :%s (siehe :help)",
		MsgLangUsage:    "Aufruf: :lang en|zh|zh-TW|ja|ko|es|pt|fr|de",
		MsgLangChanged:  "Sprache: %s",
		ConnectedLine:   "Verbunden über OpsCairn · %s %s (%s)",
		ErrOpenTerminal: "Ausgewähltes Terminal kann nicht geöffnet werden. Zugriff und Status prüfen.",
	},
}

func parsePOSIXLocale(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if i := strings.IndexByte(s, '@'); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), "_", "-"))
	switch s {
	case "", "c", "posix", "utf-8", "utf8":
		return ""
	}
	switch {
	case s == "zh-tw", s == "zh-hk", s == "zh-mo", strings.HasPrefix(s, "zh-hant"):
		return "zh-TW"
	case s == "zh", strings.HasPrefix(s, "zh-"):
		return "zh-CN"
	case s == "en", strings.HasPrefix(s, "en-"):
		return "en-US"
	case s == "ja", strings.HasPrefix(s, "ja-"):
		return "ja-JP"
	case s == "ko", strings.HasPrefix(s, "ko-"):
		return "ko-KR"
	case s == "es", strings.HasPrefix(s, "es-"):
		return "es-ES"
	case s == "pt", strings.HasPrefix(s, "pt-"):
		return "pt-BR"
	case s == "fr", strings.HasPrefix(s, "fr-"):
		return "fr-FR"
	case s == "de", strings.HasPrefix(s, "de-"):
		return "de-DE"
	default:
		return ""
	}
}

// resolveLocale follows Priority A:
// SSH LC_ALL -> LC_MESSAGES -> LANG -> saved account preference -> en-US.
func resolveLocale(env map[string]string, userLocale string) string {
	for _, key := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if loc := parsePOSIXLocale(env[key]); loc != "" {
			return loc
		}
	}
	if _, ok := termLocales[userLocale]; ok {
		return userLocale
	}
	return defaultTermLocale
}

func messagesFor(locale string) termMessages {
	if msg, ok := termLocales[locale]; ok {
		return msg
	}
	return termLocales[defaultTermLocale]
}

func resolveLangArg(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	lower := strings.ToLower(strings.ReplaceAll(s, "_", "-"))
	switch lower {
	case "tw", "hant":
		return "zh-TW"
	case "cn", "hans":
		return "zh-CN"
	}
	for loc := range termLocales {
		if strings.ToLower(loc) == lower {
			return loc
		}
	}
	return parsePOSIXLocale(s)
}

func isAllowedTermEnv(name string) bool {
	switch name {
	case "LC_ALL", "LC_MESSAGES", "LANG", "LC_CTYPE":
		return true
	default:
		return false
	}
}

func detectTermCaps(term string, env map[string]string) termCaps {
	t := strings.ToLower(strings.TrimSpace(term))
	if t == "" || t == "dumb" {
		return termCaps{color: false, utf8: false}
	}
	color := t != "vt52"
	utf8OK := true
	for _, key := range []string{"LC_ALL", "LC_CTYPE", "LANG"} {
		v := strings.TrimSpace(env[key])
		if v == "" {
			continue
		}
		lower := strings.ToLower(v)
		if strings.Contains(lower, "utf-8") || strings.Contains(lower, "utf8") {
			utf8OK = true
			break
		}
		if lower == "c" || lower == "posix" || strings.Contains(lower, ".") {
			utf8OK = false
			break
		}
	}
	return termCaps{color: color, utf8: utf8OK}
}
