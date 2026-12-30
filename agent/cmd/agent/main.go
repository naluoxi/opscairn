// Agent 主程序。
//
// 注册流（D033，Komari 形式）：首次启动带 -token 调 Enroll 自动注册，
// 运行凭据以 0600 权限落盘；之后启动直接读凭据建 Connect 长连接，
// 不再消耗令牌。身份丢失时明确停止并人工恢复；不得自动覆盖已有绑定。
//
// 依赖边界：本 module 只依赖 proto 与系统层，不 import 控制端业务包。
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	mountmanager "github.com/naluoxi/opscairn/agent/internal/personalspace"
	"github.com/naluoxi/opscairn/agent/internal/smartcollector"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/diskhealth"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/monitoringwire"
	"github.com/naluoxi/opscairn/proto/paneltrust"
	"github.com/naluoxi/opscairn/proto/personalspace"
	"github.com/naluoxi/opscairn/proto/sshexec"
	"github.com/naluoxi/opscairn/proto/tcpstream"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
)

var (
	version       = "0.0.1-dev"
	buildCommit   = ""
	packageArch   = runtime.GOARCH
	installMethod string
)

// heartbeatInterval 是心跳周期。语义只表达通道存活。
const heartbeatInterval = 3 * time.Second

// agentState 是本地保存的运行身份。含秘密，权限必须 0600。
type agentState struct {
	AgentID    string `json:"agent_id"`
	Credential string `json:"credential"`
}

func main() {
	runUpdateGuard()
	if len(os.Args) > 1 && os.Args[1] == "-internal-darwin-mount" {
		os.Exit(mountmanager.DarwinMountCommand(os.Args[2:]))
	}
	if runtime.GOOS == "darwin" && len(os.Args) > 1 && os.Args[1] == "-internal-darwin-service-install" {
		os.Exit(runServiceInstaller(os.Args[2:]))
	}
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[agent] ")
	if runAsService(runAgent) {
		return
	}
	runAgent(context.Background())
}

func runAgent(lifetime context.Context) {
	endpoint := flag.String("endpoint", "", "控制端 Agent 接入地址，如 127.0.0.1:9091（mTLS）")
	token := flag.String("token", "", "一次性令牌，用于首次注册或重新接入")
	statePath := flag.String("state", "", "运行凭据保存路径（默认：可执行文件同目录的 agent-state.json）")
	caPath := flag.String("ca", "", "可信渠道预置的控制端 CA PEM 路径（首次 TLS 注册必需）")
	plaintext := flag.Bool("plaintext", false, "强制明文传输（仅本地开发，控制端默认监听 127.0.0.1:9090）")
	showVersion := flag.Bool("version", false, "输出 Agent 版本后退出")
	enrollOnly := flag.Bool("enroll-only", false, "保存或验证 Agent 身份后退出")
	showBuildCommit := flag.Bool("build-commit", false, "输出 Agent 构建源码提交后退出")
	checkUpdate := flag.String("check-update-agent", "", "仅检查本地身份是否匹配待更新的 Agent ID")
	checkIdentity := flag.Bool("check-identity", false, "检查 Linux 本地身份文件")
	checkReplacement := flag.String("check-replacement", "", "检查本地身份文件和待恢复的 Agent ID")
	replaceAgent := flag.String("replace-agent", "", "使用重新接入令牌更新 TLS 身份，需配合 -enroll-only")
	flag.StringVar(&dockerManager.Host, "docker-socket", "unix:///var/run/docker.sock", "Docker 管理套接字路径。挂载该套接字将授予主机高权限")
	smartConfigPath := flag.String("smart-sampling-config", "", "可选 SMART 采样 JSON 配置文件")
	disableRemoteUpdate := flag.Bool("disable-remote-update", false, "禁止由 Panel 发起的一键升级和自动升级")
	templateVersion := flag.Bool("service-template-version", false, "输出支持的服务模板修订后退出")
	flag.Parse()
	if *templateVersion {
		fmt.Println("2")
		return
	}
	if *showVersion {
		fmt.Println(version)
		return
	}

	if *showBuildCommit {
		fmt.Println(buildCommit)
		return
	}

	if *smartConfigPath != "" {
		config, err := smartcollector.LoadConfig(*smartConfigPath)
		if err != nil {
			log.Fatalf("Invalid SMART sampling configuration: %v", err)
		}
		smartCollector.Config = config
	}
	if *statePath == "" {
		derived, err := defaultStatePath()
		if err != nil {
			log.Fatalf("Could not determine the default state path: %v", err)
		}
		*statePath = derived
	}
	if *checkIdentity || *checkReplacement != "" || *checkUpdate != "" {
		if *checkIdentity && *checkReplacement != "" || *replaceAgent != "" || *enrollOnly ||
			*checkUpdate != "" && (*checkIdentity || *checkReplacement != "" || *token != "") {
			log.Fatal("Identity checks cannot be combined with enrollment or recovery arguments")
		}
		var err error
		if *checkReplacement != "" {
			err = preflightReplacement(*statePath, *checkReplacement, *token)
		} else if *checkUpdate != "" {
			err = checkUpdateIdentity(*statePath, *checkUpdate)
		} else {
			err = checkLocalIdentity(*statePath)
		}
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("本地身份检查通过")
		fmt.Fprintln(os.Stderr, "Local identity check passed.")
		return
	}
	if *endpoint == "" {
		log.Fatalf("Missing -endpoint (the Panel's Agent endpoint)")
	}
	if *replaceAgent != "" {
		if !*enrollOnly || *plaintext {
			log.Fatal("Explicit recovery requires TLS and enroll-only mode")
		}
		if err := preflightReplacement(*statePath, *replaceAgent, *token); err != nil {
			log.Fatal(err)
		}
	}
	updateConfig := &updateOptions{statePath: *statePath, disabled: *disableRemoteUpdate}
	releaseIdentity, err := updateConfig.acquireLock()
	if err != nil {
		log.Fatal("Could not lock the identity directory. Check for another Agent process and verify directory permissions.")
	}
	defer releaseIdentity()

	ctx, stop := signal.NotifyContext(lifetime, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if *replaceAgent != "" {
		backup, err := beginReplacement(*statePath, *replaceAgent, *token)
		if err != nil {
			log.Fatal("Recovery preparation did not complete. Check the retained backup and current identity files before issuing another command.")
		}
		log.Printf("Private identity backup retained at %s. The old identity will no longer be used to connect.", backup)
	}

	conn, err := openAgentConnectionForAttempt(ctx, *endpoint, *statePath, *token, *caPath, *plaintext, *replaceAgent != "")
	if err != nil {
		if *replaceAgent != "" {
			log.Fatal("Recovery did not complete and the token may have been used. The private backup, attempt record and current identity files were retained. Check Panel before issuing another command.")
		}
		log.Fatal(err)
	}
	defer conn.Close()
	if *replaceAgent != "" {
		if err := finishReplacement(*statePath, *replaceAgent); err != nil {
			log.Fatal(err)
		}
	}
	if *enrollOnly {
		return
	}
	installMethod = localInstallMethod(*statePath)
	var updates remoteUpdater
	if !*plaintext {
		updates = updateConfig.updater()
		go certificateMaintenance(ctx, *endpoint, *statePath, updateConfig)
	}
	runSessionLoop(ctx, conn, *statePath, updates)
}

// openAgentConnection never enrolls an existing identity, including incomplete
// identity files. A missing certificate is a recovery error, not a new enrollment.
func openAgentConnection(ctx context.Context, endpoint, statePath, token, caPath string, plaintext bool) (*grpc.ClientConn, error) {
	return openAgentConnectionForAttempt(ctx, endpoint, statePath, token, caPath, plaintext, false)
}

func openAgentConnectionForAttempt(ctx context.Context, endpoint, statePath, token, caPath string, plaintext, replacement bool) (*grpc.ClientConn, error) {
	cf := certPathsFor(statePath)
	_, stateErr := os.Stat(statePath)
	if stateErr != nil && !os.IsNotExist(stateErr) {
		return nil, errors.New("cannot read Agent identity state")
	}
	var transport credentials.TransportCredentials
	if stateErr == nil {
		state, err := loadState(statePath)
		if err != nil {
			return nil, errors.New("existing Agent identity is invalid; restore the original identity")
		}
		if plaintext {
			for _, filename := range []string{cf.Cert, cf.Key, cf.CA} {
				if _, err := os.Stat(filename); !os.IsNotExist(err) {
					return nil, errors.New("an existing or incomplete TLS identity cannot be downgraded to plaintext")
				}
			}
			transport = insecure.NewCredentials()
		} else {
			certificate, certErr := os.ReadFile(cf.Cert)
			bundle, caErr := os.ReadFile(cf.CA)
			if certErr != nil || caErr != nil || validateRenewedCertificate(cf, state.AgentID, certificate, bundle) != nil {
				return nil, errors.New("existing certificate identity is invalid or expired; restore the original identity")
			}
			transport, err = mtlsCredentials(cf)
			if err != nil {
				return nil, fmt.Errorf("restore existing mTLS identity without re-enrollment: %w", err)
			}
		}
	} else {
		if !replacement {
			if _, err := os.Lstat(replacementMarker(statePath)); err == nil || !os.IsNotExist(err) {
				return nil, errors.New("a recovery attempt is already recorded; check Panel and the private backup before issuing another enrollment command")
			}
		}
		if plaintext {
			return nil, errors.New("first-time enrollment requires a TLS endpoint and a trusted CA")
		}
		if token == "" {
			return nil, errors.New("first-time enrollment requires -token and a trusted -ca")
		}
		// Partial registration must not overwrite already-issued credentials.
		for _, filename := range []string{cf.Cert, cf.Key} {
			if _, err := os.Stat(filename); !os.IsNotExist(err) {
				return nil, errors.New("incomplete certificate identity; restore the original identity before retrying")
			}
		}
		var err error
		transport, err = bootstrapCredentials(caPath)
		if err != nil {
			return nil, err
		}
	}
	newConnection := func(creds credentials.TransportCredentials) (*grpc.ClientConn, error) {
		return grpc.NewClient(endpoint, grpc.WithTransportCredentials(creds), grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}))
	}
	conn, err := newConnection(transport)
	if err != nil || stateErr == nil {
		return conn, err
	}
	registrationCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, err = enroll(registrationCtx, agentv1.NewAgentChannelClient(conn), token, statePath, cf)
	conn.Close()
	if err != nil {
		return nil, err
	}
	transport, err = mtlsCredentials(cf)
	if err != nil {
		return nil, err
	}
	return newConnection(transport)
}

// runSessionLoop 是长连接循环：断线后有界退避重连；重连不重复注册。
func runSessionLoop(ctx context.Context, conn *grpc.ClientConn, statePath string, updates remoteUpdater) {
	client := agentv1.NewAgentChannelClient(conn)
	executions := newExecutionManager(ctx)
	defer executions.close()
	mountStateDir, _ := filepath.Abs(filepath.Join(filepath.Dir(statePath), "personal-space"))
	// Recovering persistent mounts can change host state. A trial must
	// obtain permission to commit before invoking the mount manager.
	var mounts *mountmanager.Manager
	getMounts := sync.OnceValue(func() *mountmanager.Manager {
		var mountErr error
		mounts, mountErr = mountmanager.New(ctx, mountmanager.Options{StateDir: mountStateDir})
		if mountErr != nil {
			log.Print("Could not restore personal file storage. Mounts are disabled for this run.")
		}
		return mounts
	})
	defer func() {
		if mounts != nil {
			cleanup, cancel := context.WithTimeout(context.Background(), 25*time.Second)
			defer cancel()
			mounts.StopAll(cleanup)
		}
	}()
	state, err := loadState(statePath)
	if err != nil {
		log.Fatalf("Failed to read %s: %v", statePath, err)
	}
	backoff := time.Second
	for {
		sessionErr := runSession(ctx, client, state, executions, updates, getMounts)
		if ctx.Err() != nil {
			log.Printf("Agent shutting down")
			return
		}
		if sessionErr != nil {
			log.Printf("Connection interrupted: %v", sessionErr)
		}
		select {
		case <-ctx.Done():
			log.Printf("Agent shutting down")
			return
		case <-time.After(backoff):
		}
		if backoff < 30*time.Second {
			backoff *= 2
		}
	}
}

// certFiles 是客户端证书三件套的落盘路径（state 同目录同基名）。
type certFiles struct {
	Cert string
	Key  string
	CA   string
}

func certPathsFor(statePath string) certFiles {
	dir := filepath.Dir(statePath)
	base := strings.TrimSuffix(filepath.Base(statePath), filepath.Ext(statePath))
	return certFiles{
		Cert: filepath.Join(dir, base+"-client-cert.pem"),
		Key:  filepath.Join(dir, base+"-client-key.pem"),
		CA:   filepath.Join(dir, base+"-ca.pem"),
	}
}

// saveCertFiles 保存注册响应里的证书三件套。私钥 0600。
func saveCertFiles(cf certFiles, resp *agentv1.EnrollResponse) error {
	files := []struct {
		path string
		data string
	}{
		{cf.Cert, resp.GetClientCertPem()},
		{cf.Key, resp.GetClientKeyPem()},
		{cf.CA, resp.GetCaCertPem()},
	}
	for _, f := range files {
		if f.data == "" {
			return fmt.Errorf("enrollment response is missing certificate data")
		}
		if err := os.WriteFile(f.path, []byte(f.data), 0o600); err != nil {
			return fmt.Errorf("write %s: %w", f.path, err)
		}
	}
	return nil
}

// mtlsCredentials 组装 mTLS 客户端凭据。服务器身份按接入地址校验，
// 因此控制端 tls_sans 必须覆盖该地址（IP 或域名）。
func mtlsCredentials(cf certFiles) (credentials.TransportCredentials, error) {
	if _, err := loadMTLSConfig(cf); err != nil {
		return nil, err
	}
	return &reloadingCredentials{files: cf}, nil
}

// bootstrapCredentials trusts only CA material provisioned through a trusted
// channel. gRPC supplies the endpoint name to TLS; no ServerName override or TOFU.
func bootstrapCredentials(caPath string) (credentials.TransportCredentials, error) {
	if caPath == "" {
		return nil, errors.New("first-time enrollment requires -ca; provision the Panel CA through a trusted channel")
	}
	caPEM, err := os.ReadFile(caPath)
	if err != nil {
		return nil, errors.New("cannot read the provisioned CA file")
	}
	pool := x509.NewCertPool()
	if len(caPEM) > 64*1024 {
		return nil, errors.New("the provisioned CA file exceeds the size limit")
	}
	valid := false
	now := time.Now()
	begin := []byte("-----BEGIN CERTIFICATE-----")
	end := []byte("-----END CERTIFICATE-----")
	for remaining := bytes.TrimSpace(caPEM); len(remaining) != 0; {
		body, rest, found := bytes.Cut(remaining, end)
		if !found || !bytes.HasPrefix(body, begin) || bytes.Contains(body[len(begin):], begin) {
			return nil, errors.New("the provisioned CA PEM must contain only CA certificates")
		}
		block, _ := pem.Decode(remaining[:len(body)+len(end)])
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, errors.New("the provisioned CA PEM must contain only CA certificates")
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage != 0 && cert.KeyUsage&x509.KeyUsageCertSign == 0 {
			return nil, errors.New("the provisioned CA certificate is invalid or cannot sign certificates")
		}
		if !now.Before(cert.NotBefore) && now.Before(cert.NotAfter) {
			pool.AddCert(cert)
			valid = true
		}
		remaining = bytes.TrimSpace(rest)
	}
	if !valid {
		return nil, errors.New("the provisioned CA bundle contains no currently valid certificate")
	}
	return credentials.NewTLS(&tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}), nil
}

// enroll 用一次性令牌注册并把运行凭据落盘（0600）。
func enroll(ctx context.Context, client agentv1.AgentChannelClient, token, statePath string, cf certFiles) (*agentState, error) {
	hostname, err := os.Hostname()
	if err != nil {
		hostname = ""
	}
	resp, err := client.Enroll(ctx, &agentv1.EnrollRequest{
		EnrollmentToken:  token,
		ReportedHostname: hostname,
		ReportedOs:       runtime.GOOS,
		ReportedArch:     packageArch,
		AgentVersion:     version,
	})
	if err != nil {
		return nil, fmt.Errorf("Agent enrollment failed: %w", err)
	}

	if resp.GetAgentId() == "" || resp.GetRuntimeCredential() == "" || resp.GetCaCertPem() == "" {
		return nil, errors.New("enrollment response is missing identity or TLS certificates")
	}
	pair, err := tls.X509KeyPair([]byte(resp.GetClientCertPem()), []byte(resp.GetClientKeyPem()))
	if err != nil {
		return nil, errors.New("invalid client certificate in enrollment response")
	}
	pool, err := paneltrust.Roots([]byte(resp.GetCaCertPem()), time.Now())
	if err != nil {
		return nil, errors.New("invalid CA in enrollment response")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil || leaf.Subject.CommonName != resp.GetAgentId() {
		return nil, errors.New("client certificate identity mismatch in enrollment response")
	}
	intermediates := x509.NewCertPool()
	for _, der := range pair.Certificate[1:] {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, errors.New("invalid certificate chain in enrollment response")
		}
		intermediates.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, errors.New("invalid client certificate chain or validity period in enrollment response")
	}
	if err := saveCertFiles(cf, resp); err != nil {
		return nil, err
	}
	state := &agentState{AgentID: resp.GetAgentId(), Credential: resp.GetRuntimeCredential()}
	if err := saveState(statePath, state); err != nil {
		return nil, err
	}
	log.Print("Agent enrolled. Runtime identity and mTLS certificates saved.")
	return state, nil
}

// agentCapabilities 是 Hello 里自报的能力清单。控制端只当登记信息，
// 不因自报给任何执行权限。
var agentCapabilities = []string{"heartbeat", "metrics", agentv1.SystemInfoCapability, monitoringwire.Capability, "tcp-forward-v1", tcpstream.HalfCloseCapability, tcpstream.ReverseCapability, "files-v1"}

// metricsInterval 是指标采样周期。与心跳分开：心跳表达通道存活，
// 指标表达主机状态，语义不同、周期也不同。
const metricsInterval = 3 * time.Second

// helloMessage 构造 Connect 的首条消息（协议要求必须是 Hello）。
func helloMessage(state *agentState, seq int64) *agentv1.AgentMessage {
	return &agentv1.AgentMessage{
		Sequence: seq,
		Payload: &agentv1.AgentMessage_Hello{Hello: &agentv1.AgentHello{
			AgentId:       state.AgentID,
			AgentVersion:  version,
			Os:            runtime.GOOS,
			Arch:          packageArch,
			InstallMethod: installMethod,
			Capabilities:  agentCapabilities,
			UnixTime:      time.Now().Unix(),
		}},
	}
}

// runSession 建立一次 Connect 长连接：首条消息必须是 Hello，
// 之后按周期发心跳与指标、驱动终端会话，同时接收控制端消息。
// 返回即连接结束。
//
// 发送侧单 goroutine 独占 stream.Send：心跳、指标、终端输出经 outCh
// 汇入，避免并发 Send 踩状态。outCh 不关闭：改用 stop 信道广播
// 「会话结束」，发送方与 pump 协程各自退出，杜绝向已关通道写入。
func runSession(ctx context.Context, client agentv1.AgentChannelClient, state *agentState, executions *executionManager, updates remoteUpdater, getMounts func() *mountmanager.Manager) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	tunnelSlots := make(chan struct{}, 16)
	// 认证在传输层：Bearer 运行凭据；消息体里的 agent_id 只做一致性核对。
	streamCtx := metadata.NewOutgoingContext(ctx,
		metadata.Pairs("authorization", "Bearer "+state.Credential))
	stream, err := client.Connect(streamCtx)
	if err != nil {
		return err
	}

	// SSH commands and reverse listeners cannot outlive either Connect
	// pump. Reap child processes before reconnect or graceful Agent exit.
	liveCtx, stopLive := context.WithCancel(streamCtx)
	var sshCommands sync.WaitGroup
	defer func() {
		stopLive()
		sshCommands.Wait()
	}()
	outCh := make(chan *agentv1.AgentMessage, 8)
	var compressMonitoring atomic.Bool
	errCh := make(chan error, 1)
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		defer stopLive()
		for {
			select {
			case msg := <-outCh:
				if compressMonitoring.Load() {
					compressMonitoringPayload(msg)
				}
				if err := stream.Send(msg); err != nil {
					select {
					case errCh <- err:
					case <-stop:
					}
					return
				}
			case <-stop:
				return
			}
		}
	}()

	msgCh := make(chan *agentv1.ControlMessage, 16)
	go func() {
		defer stopLive()
		for {
			msg, err := stream.Recv()
			if err != nil {
				select {
				case errCh <- err:
				case <-stop:
				}
				return
			}
			select {
			case msgCh <- msg:
			case <-stop:
				return
			}
		}
	}()

	seq := int64(1)
	hello := helloMessage(state, seq)
	if updates != nil {
		defer updates.disconnected()
		hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, updateCapability)
		hello.GetHello().Update = updates.hello()
	}
	trial := hello.GetHello().GetUpdate().GetPhase() == "trial"
	var mountManager *mountmanager.Manager
	var mountSession *personalMountSession
	termMgr := newTerminalManager()
	defer func() {
		if mountSession != nil {
			mountSession.close()
		}
	}()
	defer termMgr.closeAll()
	if !trial {
		mountManager = getMounts()
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, execution.Capability, execution.BackgroundCapability, sshexec.Capability)
		if runtime.GOOS == "windows" {
			hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, execution.PowerShellCapability)
		} else if os.Geteuid() == 0 {
			hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, execution.ManagementCapability, execution.PrivateInputCapability)
		}
		hello.GetHello().ExecutionInstance = executions.instance
	}
	if trial || mountManager != nil {
		switch runtime.GOOS {
		case "linux":
			hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, personalspace.Capability, personalspace.NamespaceCapability)
		case "darwin":
			hello.GetHello().Capabilities = append(hello.GetHello().Capabilities, personalspace.DarwinCapability)
		}
	}
	var allowUpdates, allowSSHExec bool
	var listeners reverseControlLease
	defer listeners.close()
	var receiptTimeout <-chan time.Time
	update := &updateSession{
		downloads: make(chan downloadEvent, 2),
		client:    client, instance: executions.instance, output: outCh,
		busy: func() bool {
			return len(tunnelSlots) > 0 || termMgr.busy() || executions.busy() || mountSession.pending.Load() != 0 || mountManager.Busy()
		},
		interrupt: func() {
			cancel()
			termMgr.closeAll()
			executions.close()
			mountSession.close()
		},
	}
	outCh <- hello

	hbTicker := time.NewTicker(heartbeatInterval)
	defer hbTicker.Stop()
	smartCh := make(chan smartUpload, 1)
	var pendingSmart smartReceipt
	smartPolicy := &smartSession{
		parent: streamCtx, output: outCh,
		updates: make(chan *agentv1.SmartPolicy, 1), leases: make(chan *agentv1.SmartLease, 4),
	}
	var smartPolicyStarted, smartLeaseV2, syncSnapshots bool
	defer func() {
		cancel()
		smartPolicy.close()
	}()
	metricsCh := make(chan *agentv1.HostMetrics, 1)
	var systemInfo systemInfoSender
	startServices := func() {
		mountManager = getMounts()
		mountSession = newPersonalMountSession(streamCtx, mountManager, client, tunnelSlots, outCh)
		mountSession.terminals = termMgr
		go collectMetrics(ctx, stop, metricsCh, mountManager.OwnsPartition)
	}
	if !trial {
		startServices()
	}
	startSmart := func() {
		if !smartPolicyStarted && smartcollector.Supported() {
			smartPolicyStarted = true
			go collectSmart(streamCtx, stop, smartCh, smartPolicy, syncSnapshots)
			if smartLeaseV2 {
				go smartPolicy.runLeases()
			} else {
				go smartPolicy.runLegacy()
			}
		}
	}
	for {
		select {
		case <-ctx.Done():
			_ = stream.CloseSend()
			return nil
		case err := <-errCh:
			return err
		case <-receiptTimeout:
			// The installed file is already committed. Reconnect to resend the
			// durable receipt without retrying the switch or rolling it back.
			return errors.New("update receipt timed out")
		case msg := <-msgCh:
			if trial || updates != nil && updates.blocked() {
				switch msg.GetPayload().(type) {
				case *agentv1.ControlMessage_ServerHello, *agentv1.ControlMessage_Update, *agentv1.ControlMessage_Ack:
				case *agentv1.ControlMessage_PersonalMount:
					// Let an existing mount release its resources while downloading.
					if trial || msg.GetPersonalMount().GetAction() != agentv1.PersonalMountAction_PERSONAL_MOUNT_ACTION_STOP {
						continue
					}
				case *agentv1.ControlMessage_TerminalProbe, *agentv1.ControlMessage_TerminalInput, *agentv1.ControlMessage_TerminalResize, *agentv1.ControlMessage_TerminalClose:
					if trial {
						continue
					}
				default:
					continue
				}
			}
			switch payload := msg.GetPayload().(type) {
			case *agentv1.ControlMessage_Update:
				if allowUpdates {
					updates.command(streamCtx, payload.Update, update)
					if trial && !updates.blocked() && !updates.awaitingReceipt() {
						trial = false
						startServices()
						startSmart()
					}
				}
			case *agentv1.ControlMessage_ServerHello:
				allowSSHExec = slices.Contains(payload.ServerHello.GetAllowedCapabilities(), sshexec.Capability)
				allowUpdates = updates != nil && slices.Contains(payload.ServerHello.GetAllowedCapabilities(), updateCapability)
				if slices.Contains(payload.ServerHello.GetAllowedCapabilities(), tcpstream.ReverseCapability) {
					listeners.renew(liveCtx)
				} else {
					listeners.close()
				}
				log.Printf("Panel version=%s", msg.GetServerHello().GetServerVersion())
				smartLeaseV2 = slices.Contains(payload.ServerHello.GetAllowedCapabilities(), diskhealth.LeaseCapability)
				syncSnapshots = smartLeaseV2 && slices.Contains(payload.ServerHello.GetAllowedCapabilities(), diskhealth.SnapshotSyncCapability)
				systemInfo.enabled = slices.Contains(payload.ServerHello.GetAllowedCapabilities(), agentv1.SystemInfoCapability)
				compressMonitoring.Store(slices.Contains(payload.ServerHello.GetAllowedCapabilities(), monitoringwire.Capability))
				if !trial {
					startSmart()
				}
			case *agentv1.ControlMessage_Ack:
				ack := msg.GetAck()
				if ack.GetAccepted() && listeners.ctx != nil {
					listeners.renew(liveCtx)
				}
				pendingSmart.confirm(msg)
				systemInfo.confirm(msg)
				if !ack.GetAccepted() {
					log.Printf("Message %d rejected: %s", ack.GetSequence(), ack.GetReason())
				}
			case *agentv1.ControlMessage_PersonalMount:
				mountSession.enqueue(payload.PersonalMount)
			case *agentv1.ControlMessage_FileOpen:
				select {
				case tunnelSlots <- struct{}{}:
					go func(open *agentv1.FileOpen) {
						defer func() { <-tunnelSlots }()
						runFiles(streamCtx, client, open)
					}(payload.FileOpen)
				default:
					log.Print("File transfer concurrency limit reached")
				}
			case *agentv1.ControlMessage_SmartPolicy:
				if smartPolicyStarted && !smartLeaseV2 {
					smartPolicy.submit(payload.SmartPolicy)
				}
			case *agentv1.ControlMessage_SmartLease:
				if smartLeaseV2 {
					select {
					case smartPolicy.leases <- payload.SmartLease:
					default:
						// Renewal is retried on the next tick; the current deadline still applies.
					}
				}
			case *agentv1.ControlMessage_SmartOpen:
				select {
				case tunnelSlots <- struct{}{}:
					go func(open *agentv1.FileOpen) {
						defer func() { <-tunnelSlots }()
						runSmart(streamCtx, client, open, smartPolicy)
					}(payload.SmartOpen)
				default:
					log.Print("SMART channel concurrency limit reached")
				}
			case *agentv1.ControlMessage_DockerOpen:
				select {
				case tunnelSlots <- struct{}{}:
					go func(open *agentv1.FileOpen) { defer func() { <-tunnelSlots }(); runDocker(streamCtx, client, open) }(payload.DockerOpen)
				default:
					log.Print("Docker channel concurrency limit reached")
				}
			case *agentv1.ControlMessage_ExecutionOpen:
				open := payload.ExecutionOpen
				if open.GetSshExec() && !allowSSHExec {
					continue
				}
				select {
				case tunnelSlots <- struct{}{}:
					if open.GetSshExec() {
						sshCommands.Go(func() {
							defer func() { <-tunnelSlots }()
							runSSHExec(liveCtx, client, open)
						})
					} else {
						go func() {
							defer func() { <-tunnelSlots }()
							executions.serve(streamCtx, client, open)
						}()
					}
				default:
					log.Print("Execution channel concurrency limit reached")
				}
			case *agentv1.ControlMessage_ReverseListen:
				if listeners.ctx == nil || listeners.ctx.Err() != nil {
					continue
				}
				select {
				case tunnelSlots <- struct{}{}:
					go func(ctx context.Context, ticket *agentv1.ReverseTicket) {
						defer func() { <-tunnelSlots }()
						runReverseListener(ctx, client, ticket, tunnelSlots)
					}(listeners.ctx, payload.ReverseListen)
				default:
					log.Print("TCP listener concurrency limit reached")
				}
			case *agentv1.ControlMessage_TunnelOpen:
				select {
				case tunnelSlots <- struct{}{}:
					go func(open *agentv1.TunnelOpen) {
						defer func() { <-tunnelSlots }()
						runTunnel(streamCtx, client, open)
					}(payload.TunnelOpen)
				default:
					log.Print("TCP forwarding concurrency limit reached")
				}
			case *agentv1.ControlMessage_TerminalOpen:
				s, err := termMgr.open(payload.TerminalOpen.GetSessionId(), payload.TerminalOpen.GetShell(),
					int(payload.TerminalOpen.GetCols()), int(payload.TerminalOpen.GetRows()), payload.TerminalOpen.GetPrivateMountNamespace() && mountManager.NamespaceUsable())
				if err != nil {
					log.Printf("Failed to open terminal: %v", err)
					sendTerminal(outCh, stop, &agentv1.AgentMessage{
						Payload: &agentv1.AgentMessage_TerminalClosed{TerminalClosed: &agentv1.TerminalClosed{
							SessionId: payload.TerminalOpen.GetSessionId(),
							ExitCode:  -1,
							Reason:    err.Error(),
						}},
					})
					continue
				}
				go termMgr.pump(s, outCh, stop)
			case *agentv1.ControlMessage_TerminalProbe:
				if _, ok := termMgr.get(payload.TerminalProbe.GetSessionId()); ok {
					sendTerminal(outCh, stop, &agentv1.AgentMessage{
						Payload: &agentv1.AgentMessage_TerminalProbe{TerminalProbe: payload.TerminalProbe},
					})
				}
			case *agentv1.ControlMessage_TerminalInput:
				if s, ok := termMgr.get(payload.TerminalInput.GetSessionId()); ok {
					if err := s.writeInput(payload.TerminalInput.GetData()); err != nil {
						log.Printf("Terminal write failed session=%s: %v", payload.TerminalInput.GetSessionId(), err)
					}
				}
			case *agentv1.ControlMessage_TerminalResize:
				if s, ok := termMgr.get(payload.TerminalResize.GetSessionId()); ok {
					if err := s.resize(int(payload.TerminalResize.GetCols()), int(payload.TerminalResize.GetRows())); err != nil {
						log.Printf("Terminal resize failed session=%s: %v", payload.TerminalResize.GetSessionId(), err)
					}
				}
			case *agentv1.ControlMessage_TerminalClose:
				if s, ok := termMgr.get(payload.TerminalClose.GetSessionId()); ok {
					s.close()
					termMgr.remove(payload.TerminalClose.GetSessionId())
				}
			}
			if allowUpdates && updates.awaitingReceipt() {
				if receiptTimeout == nil {
					receiptTimeout = time.After(15 * time.Second)
				}
			} else {
				receiptTimeout = nil
			}
		case event := <-update.downloads:
			updates.advance(streamCtx, update, &event)
		case <-hbTicker.C:
			if updates != nil {
				updates.advance(streamCtx, update, nil)
			}
			seq++
			outCh <- &agentv1.AgentMessage{
				Sequence: seq,
				Payload: &agentv1.AgentMessage_Heartbeat{Heartbeat: &agentv1.Heartbeat{
					AgentId:  state.AgentID,
					UnixTime: time.Now().Unix(),
				}},
			}
		case snapshot := <-smartCh:
			seq++
			pendingSmart.send(outCh, seq, snapshot)
		case m := <-metricsCh:
			m.AgentId = state.AgentID
			m.UnixTime = time.Now().Unix()
			seq++
			systemInfo.prepare(m, seq, time.Now())
			outCh <- &agentv1.AgentMessage{
				Sequence: seq,
				Payload:  &agentv1.AgentMessage_Metrics{Metrics: m},
			}
		}
	}
}

// defaultStatePath 返回可执行文件同目录下的状态路径。
// 不用 CWD：Windows 服务等场景 CWD 是系统目录，不可写也不可预期；
// 可执行文件同目录在各平台行为一致。需要自定义时用 -state。
// 跨平台原则见 D034。
func defaultStatePath() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(exe), "agent-state.json"), nil
}

func loadState(path string) (*agentState, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var state agentState
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if state.AgentID == "" || state.Credential == "" {
		return nil, fmt.Errorf("%s contains incomplete identity data", path)
	}
	return &state, nil
}

func saveState(path string, state *agentState) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("serialize Agent credentials: %w", err)
	}
	// 0600：文件含运行秘密，同组其他用户也不可读。
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
