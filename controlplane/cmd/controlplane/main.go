// 控制端主程序。
//
// 职责：加载配置 → 连接 PostgreSQL → 应用迁移账本 → 加载/创建 CA →
// 起 HTTP（Gin）→ 起 Agent 接入（明文 + mTLS 双 listener）→ 优雅退出。
//
// 子命令：
//
//	host add --name <资产名> [--endpoint 127.0.0.1:9091]
//	    预创建资产并输出带注册令牌的安装命令（D033，Komari 形式）。
package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/agentinstall"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/ailibrary"
	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/alertnotify"
	"github.com/naluoxi/opscairn/controlplane/internal/api"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/gateterm"
	"github.com/naluoxi/opscairn/controlplane/internal/gateway"
	"github.com/naluoxi/opscairn/controlplane/internal/guacamole"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/jdbcworker"
	"github.com/naluoxi/opscairn/controlplane/internal/mcpserver"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/controlplane/internal/oauth"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
	"github.com/naluoxi/opscairn/controlplane/internal/panelrelease"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
	"github.com/naluoxi/opscairn/controlplane/internal/registration"
	"github.com/naluoxi/opscairn/controlplane/internal/sandboxapi"
	"github.com/naluoxi/opscairn/controlplane/internal/spaceowner"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/sshgate"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
	"github.com/naluoxi/opscairn/controlplane/internal/systemsettings"
	agentv1 "github.com/naluoxi/opscairn/proto/agent/v1"
	"github.com/naluoxi/opscairn/proto/workspace"
	"github.com/naluoxi/opscairn/proto/workspace/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
)

func main() {
	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("[controlplane] ")

	if len(os.Args) == 2 && os.Args[1] == "credential-key" {
		key := make([]byte, 32)
		_, _ = rand.Read(key)
		fmt.Println(base64.StdEncoding.EncodeToString(key))
		clear(key)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "auth" {
		if err := runAuthCommand(os.Args[2:]); err != nil {
			log.Fatalf("auth 命令失败: %v", err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "host" {
		if err := runHostCommand(os.Args[2:]); err != nil {
			log.Fatalf("host 命令失败: %v", err)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "user" {
		if err := runUserCommand(os.Args[2:]); err != nil {
			log.Fatalf("user 命令失败: %v", err)
		}
		return
	}

	configPath := flag.String("config", "config.yaml", "配置文件路径")
	dotEnvPath := flag.String("env", ".env", "本地秘密文件路径，传空字符串跳过")
	flag.Parse()

	if err := run(*configPath, *dotEnvPath); err != nil {
		log.Fatalf("Panel startup failed: %v", err)
	}
}

func run(configPath, dotEnvPath string) (runErr error) {
	// 先保证 .env 存在（缺失则创建模板），再读配置——
	// Load 需要从同一个文件取秘密覆盖层。
	created, err := config.EnsureDotEnv(dotEnvPath)
	if err != nil {
		return err
	}
	if created {
		log.Printf("Created template %s. Set the database connection details and restart the Panel.", dotEnvPath)
	}

	cfg, legacyLogin, err := config.LoadStartup(configPath, dotEnvPath)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	panel, err := store.OpenPanel(ctx, cfg.DSN())
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer panel.Close()
	db := panel.DB

	res, err := store.Migrate(ctx, db, controlplane.MigrationsFS, libraryMigration(cfg))
	if err != nil {
		return err
	}
	if res.Baseline {
		log.Printf("Initialized the database from the complete schema, covering %d migrations", len(res.Applied))
	} else if len(res.Applied) == 0 {
		log.Printf("Database schema is up to date")
	} else {
		log.Printf("Applied %d migrations: %s", len(res.Applied), strings.Join(res.Applied, ", "))
	}

	ca, err := pki.LoadOrCreateCA(context.Background(), db)
	if err != nil {
		return err
	}

	hub := agentapi.NewHub()
	ids, err := idgen.New(int64(cfg.Server.NodeID))
	if err != nil {
		return err
	}
	authSvc := auth.NewService(db, time.Duration(cfg.Auth.SessionTTLHours)*time.Hour, cfg.Auth.BcryptCost, ids)
	vault, err := credential.New(cfg.Credentials.MasterKey)
	if err != nil && !errors.Is(err, credential.ErrUnavailable) {
		return err
	}
	if err := authSvc.InitializeLoginSettings(context.Background(), cfg.Auth, vault, legacyLogin); err != nil {
		return fmt.Errorf("initialize database-backed login settings: %w", err)
	}
	if vault == nil {
		log.Printf("CREDENTIALS_MASTER_KEY is not configured. SSH credential storage and SSH connections are unavailable.")
	}

	// 首启引导（D043）：用户表为空时自动建 admin 并打印一次性密码。
	// 密码落 stdout 仅此一次；systemd/docker 部署请从日志抓取后立即改密。
	if name, password, created, err := authSvc.Bootstrap(context.Background()); err != nil {
		return err
	} else if created {
		fmt.Printf("\n==================================================\n"+
			"  首次启动：用户表为空，已创建管理员账户（仅本次显示）\n"+
			"  Administrator account created on first run. The username and initial password are shown below only once.\n"+
			"    用户名：%s\n"+
			"    密  码：%s\n", name, password)
		if cfg.Auth.Disabled {
			fmt.Printf("  注意：AUTH_DISABLED=true，当前认证被豁免；\n")
			fmt.Printf("        关闭豁免后可用上述账户登录。\n")
		}
		fmt.Printf("==================================================\n\n")
	}

	enrollSvc := enrollment.NewService(db, time.Duration(cfg.Enrollment.TokenTTLHours)*time.Hour, ca, ids)
	invStore := inventory.NewStore(db, ids)
	invStore.WithPanelSession(panel.Session)
	onlineThreshold := time.Duration(cfg.Agent.OnlineThresholdSeconds) * time.Second
	if err := invStore.StartPublicMonitor(context.Background(), onlineThreshold); err != nil {
		return fmt.Errorf("initialize public monitoring snapshot: %w", err)
	}
	defer invStore.StopPublicMonitor()
	enrollSvc.WithMonitorObserver(invStore)
	retentionCtx, stopRetention := context.WithCancel(context.Background())
	defer stopRetention()
	go invStore.RunRetention(retentionCtx)
	var authorizer authz.Authorizer = authz.NewService(db, authSvc, ids)
	if cfg.Auth.Disabled {
		authorizer = authz.AllowAll{}
	}
	apiServer := api.NewServer(invStore, onlineThreshold, hub, authSvc, authorizer, cfg.Auth.Disabled, time.Duration(cfg.Auth.SessionTTLHours)*time.Hour, cfg.Auth.CookieSecure)
	if cfg.RDP.Enabled {
		stop, err := guacamole.StartDaemon(retentionCtx)
		if err != nil {
			return fmt.Errorf("start bundled guacd: %w", err)
		}
		defer stop()
		apiServer.WithGuacd(guacamole.DaemonAddress)
	}
	if cfg.PersonalSpace.Enabled {
		storage, stop, err := spaceowner.StartLocal(retentionCtx, cfg.PersonalSpace.DataDir)
		if err != nil {
			log.Printf("Built-in personal space storage is unavailable: %v", err)
		} else {
			defer stop()
			spaces := personalspace.New(db, storage, hub, authSvc, authorizer, invStore, cfg.PersonalSpace, cfg.Server.NodeID)
			if err := spaces.Start(); err != nil {
				return fmt.Errorf("restore personal space mounts: %w", err)
			}
			defer spaces.Close()
			apiServer.WithPersonalSpace(spaces)
		}
	}
	settings := systemsettings.New(db, authSvc).WithVault(vault).WithPersonalSpaceDefault(cfg.PersonalSpace.DefaultCapacityBytes)
	node := sandboxapi.New(db, authSvc, enrollSvc.Authorities(), settings)
	if !cfg.Auth.Disabled {
		apiServer.WithSandbox(node, cfg.Agent.TLSListen)
		go node.Cleanup(retentionCtx)
	}
	var releases panelrelease.Cache
	apiServer.WithPanelReleases(&releases)
	go releases.Run(retentionCtx, settings.GitHubAPIProxy)
	installer, err := agentinstall.New(cfg.Enrollment, settings.OpenGitHubAsset)
	if err != nil {
		return err
	}
	apiServer.WithAgentEnrollment(enrollSvc, installer, cfg.Enrollment)
	hub.StartUpdates(retentionCtx, db, authSvc, installer)

	sshService := sshaccess.NewService(db, ids, vault, authorizer, authSvc)
	apiServer.WithSSH(sshService).WithVNCVault(vault)
	if manager, ok := authorizer.(*authz.Service); ok {
		mcpOAuth := oauth.New(db, ids, authSvc, manager).WithCIMDProxy(settings.CIMDProxyConfig)
		apiServer.WithOAuth(mcpOAuth)
		go mcpOAuth.RunCleanup(retentionCtx)
		notifications := alertnotify.New(db, vault, authSvc, ids)
		alerts := monitoralerts.NewService(db, ids, manager, authSvc, notifications).WithMetrics(invStore)
		apiServer.WithMonitoringAlerts(alerts, notifications)
		alertCtx, stopAlerts := context.WithCancel(retentionCtx)
		var alertWorkers sync.WaitGroup
		alertWorkers.Add(2)
		go func() {
			defer alertWorkers.Done()
			runMonitoringAlerts(alertCtx, alerts)
		}()
		go func() {
			defer alertWorkers.Done()
			notifications.Run(alertCtx)
		}()
		defer func() {
			stopAlerts()
			alertWorkers.Wait()
		}()
		apiServer.WithSettings(settings)
		memories := memory.New(db, ids, authSvc).WithEmbeddings(settings)
		indexCtx, stopIndex := context.WithCancel(retentionCtx)
		indexDone := make(chan struct{})
		go func() {
			defer close(indexDone)
			memories.RunEmbeddings(indexCtx)
		}()
		defer func() {
			stopIndex()
			<-indexDone
		}()
		apiServer.WithMemory(memories)
		library := ailibrary.New(db, ids, vault, cfg.AIExecution.LibraryDir)
		if err := library.Recover(ctx); err != nil {
			return fmt.Errorf("recover AI library: %w", err)
		}
		go library.Maintain(retentionCtx)
		chat := aichat.New(db, ids, vault, manager, authSvc).WithLibrary(library).WithConversationTitles().WithApprovalReview(settings).WithWebSearch()
		chat.WithMemory(memories)
		if err := chat.Recover(context.Background()); err != nil {
			return fmt.Errorf("restore AI conversations: %w", err)
		}
		defer chat.Close()
		apiServer.WithAI(chat)
		paths := gateway.New(db, manager, authSvc, hub, sshService.GatewayClient)
		sshService.WithGateway(paths)
		sshServer := sshgate.New(db, ids, authSvc, manager)
		sshServer.Start(retentionCtx, vault, hub, gateterm.New(db, manager, hub, sshService, authSvc))
		defer sshServer.Close()
		apiServer.WithSSHGateway(sshServer)
		mcpOAuth.WithGrantRevocation(sshServer.GrantRevoked)
		apiServer.WithGateway(paths)
		databases := dbworkspace.New(db, ids, vault, manager, authSvc).WithGateway(paths)
		if cfg.Workspace.DataDir != "" {
			drivers, err := jdbcworker.NewStore(cfg.Workspace.DataDir)
			if err != nil {
				return fmt.Errorf("initialize database driver directory: %w", err)
			}
			drivers.WithDownloadConfig(settings.JDBCDownloadConfig)
			databases.WithJDBCDrivers(drivers)
			if cfg.Workspace.JDBCWorkerJar != "" {
				worker, err := jdbcworker.InstalledConfig(cfg.Workspace.Java, cfg.Workspace.JDBCWorkerJar)
				if err != nil {
					return fmt.Errorf("verify JDBC runtime components: %w", err)
				}
				runtime, err := jdbcworker.NewRuntime(drivers, worker)
				if err != nil {
					return fmt.Errorf("initialize JDBC runtime: %w", err)
				}
				defer runtime.Close()
				databases.WithJDBCRuntime(runtime)
			}
		}
		defer databases.CloseTransactions()
		apiServer.WithDatabase(databases)
		registrations := registration.New(db, manager, invStore, sshService, databases)
		chat.WithRegistration(registrations)
		reads := operation.NewReadService(manager, authSvc, databases).WithDocker(invStore, hub)
		registry := aitools.New(invStore, manager, databases, reads, time.Duration(cfg.Agent.OnlineThresholdSeconds)*time.Second).WithAlerts(alerts)
		chat.WithTools(registry)
		executions := operation.NewExecutionService(db, ids, vault, manager, authSvc, hub, sshService, databases).WithLibrary(library).WithShellMaxDuration(cfg.AIExecution.ShellMaxDuration).WithReviewer(chat).WithPersonalFileCopy(apiServer).WithWorkspace(node)
		if err := executions.Recover(context.Background()); err != nil {
			return fmt.Errorf("restore execution records: %w", err)
		}
		defer executions.Close()
		mcp, err := mcpserver.New(db, ids, mcpserver.Services{
			Audit: authSvc, Access: manager, Grants: mcpOAuth, Registry: registry, Registration: registrations,
			Executions: executions, Extensions: chat, Gateway: sshServer,
		})
		if err != nil {
			return err
		}
		apiServer.WithMCP(mcp)
		chat.WithExecution(executions)
	}

	if cfg.Auth.Disabled {
		log.Printf("WARNING: Authentication is disabled (auth.disabled / AUTH_DISABLED). All requests run as dev. Use this only for local development, never in production.")
	}

	// 两个 Agent 监听可独立关闭。明文仅用于开发，正式接入使用 mTLS。
	var grpcServers []*grpc.Server
	errCh := make(chan error, 3) // HTTP and up to two Agent listeners

	plainLis, tlsLis, err := openAgentListeners(cfg.Agent)
	if err != nil {
		return err
	}
	metricCtx, stopMetrics := context.WithCancel(retentionCtx)
	metricsDone := make(chan struct{})
	go func() {
		defer close(metricsDone)
		invStore.RunMetrics(metricCtx)
	}()
	stopAgents := sync.OnceFunc(func() {
		for _, server := range grpcServers {
			server.Stop()
		}
	})
	defer func() {
		stopAgents()
		stopMetrics()
		<-metricsDone
		timeout := 20 * time.Second
		select {
		case <-panel.Lost():
			// Another instance has taken over. Do not replay our queue.
			timeout = 0
		default:
		}
		drain, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		runErr = errors.Join(runErr, invStore.DrainMetrics(drain))
	}()
	if plainLis != nil {
		grpcPlain := grpc.NewServer(agentapi.StreamAuth(enrollSvc),
			grpc.KeepaliveParams(keepalive.ServerParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}),
			grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second}))
		agentv1.RegisterAgentChannelServer(grpcPlain, agentapi.NewServer(enrollSvc, invStore, hub))
		grpcServers = append(grpcServers, grpcPlain)
		go func() {
			log.Printf("Agent gRPC listening on %s (plaintext, development only)", cfg.Agent.Listen)
			if err := grpcPlain.Serve(plainLis); err != nil {
				errCh <- fmt.Errorf("Agent plaintext gRPC server stopped: %w", err)
			}
		}()
	}

	if tlsLis != nil {
		// VerifyClientCertIfGiven：注册时尚无客户端证书，握手必须放行；
		// Connect 的证书要求由应用层拦截器执行（agentapi.StreamAuth），
		// 没有 peer 证书一律 Unauthenticated。
		tlsCfg := &tls.Config{
			MinVersion: tls.VersionTLS12,
			NextProtos: []string{"h2"},
			GetConfigForClient: func(hello *tls.ClientHelloInfo) (*tls.Config, error) {
				ctx, cancel := context.WithTimeout(hello.Context(), 3*time.Second)
				defer cancel()
				return enrollSvc.Authorities().ServerTLSConfig(ctx, append([]string{workspace.ServerName}, cfg.Agent.TLSSANs...))
			},
		}
		grpcTLS := grpc.NewServer(
			grpc.Creds(credentials.NewTLS(tlsCfg)),
			grpc.KeepaliveParams(keepalive.ServerParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}),
			grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{MinTime: 5 * time.Second}),
			agentapi.StreamAuth(enrollSvc),
		)
		agentv1.RegisterAgentChannelServer(grpcTLS, agentapi.NewServer(enrollSvc, invStore, hub))
		if !cfg.Auth.Disabled {
			workspacev1.RegisterSandboxChannelServer(grpcTLS, node)
		}
		grpcServers = append(grpcServers, grpcTLS)
		go func() {
			log.Printf("Agent gRPC listening on %s (mTLS)", cfg.Agent.TLSListen)
			if err := grpcTLS.Serve(tlsLis); err != nil {
				errCh <- fmt.Errorf("Agent mTLS gRPC server stopped: %w", err)
			}
		}()
	}

	// Gin debug output can include raw redirect URLs and their query strings.
	gin.SetMode(gin.ReleaseMode)
	engine := gin.New()
	handler := panelHTTPHandler(engine, cfg.Server, os.Stdout, os.Stderr)
	if err := apiServer.Register(engine, cfg.Server.TrustedProxies...); err != nil {
		return fmt.Errorf("configure server.trusted_proxies: %w", err)
	}

	// GET /api/healthz：探活同时验证数据库连通，供上层部署与后续模块复用。
	engine.GET("/api/healthz", func(c *gin.Context) {
		if err := db.PingContext(c.Request.Context()); err != nil {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "database unavailable"})
			return
		}
		c.String(http.StatusOK, "ok")
	})

	srv := &http.Server{
		Addr:              cfg.Server.Addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("Panel HTTP listening on %s", cfg.Server.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	var retryPublication <-chan time.Time
serving:
	for {
		select {
		case runErr = <-errCh:
			break serving
		case <-panel.Lost():
			runErr = errors.New("database ownership transferred to another Panel")
			break serving
		case <-panel.Restored():
		case <-retryPublication:
		case <-ctx.Done():
			log.Printf("Received shutdown signal. Shutting down.")
			break serving
		}
		retryPublication = nil
		reload, cancel := context.WithTimeout(ctx, 10*time.Second)
		err := invStore.StartPublicMonitor(reload, onlineThreshold)
		cancel()
		if err != nil && panel.Active() && ctx.Err() == nil {
			log.Printf("[public-monitor] reload after database recovery failed: %v", err)
			retryPublication = time.After(5 * time.Second)
		}
	}
	// Connect is a long-lived stream. Stop it before draining accepted
	// minutes, rather than waiting for the Agent to close voluntarily.
	stopAgents()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return errors.Join(runErr, srv.Shutdown(shutdownCtx))
}

func openAgentListeners(cfg config.Agent) (plain, secure net.Listener, err error) {
	if cfg.Listen != "" {
		plain, err = net.Listen("tcp", cfg.Listen)
		if err != nil {
			return nil, nil, fmt.Errorf("listen for plaintext Agent connections on %s: %w", cfg.Listen, err)
		}
	}
	if cfg.TLSListen != "" {
		secure, err = net.Listen("tcp", cfg.TLSListen)
		if err != nil {
			if plain != nil {
				plain.Close()
			}
			return nil, nil, fmt.Errorf("listen for mTLS Agent connections on %s: %w", cfg.TLSListen, err)
		}
	}
	return plain, secure, nil
}

// runHostCommand 实现 `host add`：预创建资产 + 输出安装命令。
// 复用正式启动路径的配置、迁移与 CA，保证 CLI 面对的是同一套库结构与凭据形式。
func runHostCommand(args []string) error {
	// flag 包在第一个非 flag 参数处停止解析，先把 "add" 子命令词剥掉。
	if len(args) > 0 && args[0] == "add" {
		args = args[1:]
	}
	fs := flag.NewFlagSet("host add", flag.ExitOnError)
	name := fs.String("name", "", "资产名称（唯一）")
	endpoint := fs.String("endpoint", "127.0.0.1:9091", "Agent TLS 接入地址")
	configPath := fs.String("config", "config.yaml", "配置文件路径")
	dotEnvPath := fs.String("env", ".env", "本地秘密文件路径，传空字符串跳过")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *name == "" {
		return errors.New("缺少 --name")
	}

	cfg, _, err := config.LoadStartup(*configPath, *dotEnvPath)
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.DSN())
	if err != nil {
		return err
	}
	defer db.Close()

	res, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, libraryMigration(cfg))
	if err != nil {
		return err
	}
	if res.Baseline {
		log.Printf("数据库已按完整 schema 初始化，覆盖 %d 个历史迁移版本", len(res.Applied))
	} else if len(res.Applied) > 0 {
		log.Printf("已应用 %d 条迁移: %s", len(res.Applied), strings.Join(res.Applied, ", "))
	}

	ca, err := pki.LoadOrCreateCA(context.Background(), db)
	if err != nil {
		return err
	}
	ids, err := idgen.New(int64(cfg.Server.NodeID))
	if err != nil {
		return err
	}

	enrollSvc := enrollment.NewService(db, time.Duration(cfg.Enrollment.TokenTTLHours)*time.Hour, ca, ids)
	host, token, expiresAt, err := enrollSvc.AddHost(context.Background(), *name)
	if err != nil {
		return err
	}

	log.Printf("资产已创建：id=%d name=%s", host.ID, host.Name)
	// 令牌明文只输出这一次。
	// 安装形态按平台给（跨平台原则 D034）：二进制 + 令牌；
	// curl | sh 一键安装封装在后续切片补。
	fmt.Printf("注册令牌（仅本次显示，%s 过期）：%s\n", expiresAt.Local().Format("2006-01-02 15:04"), token)
	fmt.Printf("请通过可信渠道将以下 CA 证书保存为目标主机上的 controlplane-ca.pem：\n%s\n", ca.CACertPEM())
	fmt.Printf("Linux / macOS：\n  opscairn-agent -endpoint %s -ca controlplane-ca.pem -token %s\n", *endpoint, token)
	fmt.Printf("Windows（PowerShell）：\n  opscairn-agent.exe -endpoint %s -ca controlplane-ca.pem -token %s\n", *endpoint, token)
	return nil
}

// runUserCommand 实现用户管理子命令：
//
//	user add --name <用户名>    创建用户并输出一次性初始密码
//	user list                  列出全部用户
//
// 复用正式启动路径的配置与迁移；密码只在创建时展示一次。
func runUserCommand(args []string) error {
	if len(args) == 0 {
		return errors.New("用法: user add --name <用户名> | user list")
	}
	sub := args[0]

	fs := flag.NewFlagSet("user "+sub, flag.ExitOnError)
	configPath := fs.String("config", "config.yaml", "配置文件路径")
	dotEnvPath := fs.String("env", ".env", "本地秘密文件路径，传空字符串跳过")
	name := fs.String("name", "", "用户名（add 用）")
	role := fs.String("role", "user", "角色：admin 或 user（add 用）")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}

	cfg, _, err := config.LoadStartup(*configPath, *dotEnvPath)
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.DSN())
	if err != nil {
		return err
	}
	defer db.Close()

	res, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, libraryMigration(cfg))
	if err != nil {
		return err
	}
	if res.Baseline {
		log.Printf("数据库已按完整 schema 初始化，覆盖 %d 个历史迁移版本", len(res.Applied))
	} else if len(res.Applied) > 0 {
		log.Printf("已应用 %d 条迁移: %s", len(res.Applied), strings.Join(res.Applied, ", "))
	}

	ids, err := idgen.New(int64(cfg.Server.NodeID))
	if err != nil {
		return err
	}
	authSvc := auth.NewService(db, time.Duration(cfg.Auth.SessionTTLHours)*time.Hour, cfg.Auth.BcryptCost, ids)
	ctx := context.Background()

	switch sub {
	case "add":
		if *name == "" {
			return errors.New("缺少 --name")
		}
		user, password, err := authSvc.CreateUserWithRole(ctx, *name, *role)
		if err != nil {
			return err
		}
		log.Printf("用户已创建：id=%d name=%s", user.ID, user.Username)
		fmt.Printf("初始密码（仅本次显示，请登录后修改）：%s\n", password)
	case "list":
		users, err := authSvc.Users(ctx)
		if err != nil {
			return err
		}
		if len(users) == 0 {
			fmt.Println("（暂无用户）")
			return nil
		}
		for _, u := range users {
			fmt.Printf("%d\t%s\t%s\n", u.ID, u.Username, u.CreatedAt.Local().Format("2006-01-02 15:04"))
		}
	default:
		return fmt.Errorf("不支持子命令 %q，请使用 add 或 list", sub)
	}
	return nil
}

func libraryMigration(cfg *config.Config) store.MigrateOptions {
	vault, _ := credential.New(cfg.Credentials.MasterKey)
	return store.MigrateOptions{MigrateLibrary: ailibrary.New(nil, nil, vault, cfg.AIExecution.LibraryDir).Migrate}
}
