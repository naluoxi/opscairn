package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/config"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
)

func runAuthCommand(args []string) error {
	if len(args) == 0 || args[0] != "reset-mfa" {
		return errors.New("用法: controlplane auth reset-mfa (--username <唯一用户名> | --user-id <ID>)")
	}
	fs := flag.NewFlagSet("auth reset-mfa", flag.ContinueOnError)
	configPath := fs.String("config", "config.yaml", "配置文件路径")
	envPath := fs.String("env", ".env", "秘密文件路径")
	username := fs.String("username", "", "精确用户名")
	userID := fs.String("user-id", "", "精确用户 ID")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*username == "") == (*userID == "") {
		return errors.New("必须且只能提供 --username 或 --user-id，不支持模糊或批量匹配")
	}
	cfg, _, err := config.LoadStartup(*configPath, *envPath)
	if err != nil {
		return err
	}
	db, err := store.Open(cfg.DSN())
	if err != nil {
		return err
	}
	defer db.Close()
	if _, err := store.Migrate(context.Background(), db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		return err
	}
	ids, err := idgen.New(int64(cfg.Server.NodeID))
	if err != nil {
		return err
	}
	service := auth.NewService(db, time.Duration(cfg.Auth.SessionTTLHours)*time.Hour, cfg.Auth.BcryptCost, ids)
	var target auth.User
	query := `SELECT id,username,role,enabled FROM users WHERE username=$1`
	var value any = *username
	if *userID != "" {
		number, err := strconv.ParseInt(*userID, 10, 64)
		if err != nil || number <= 0 || strconv.FormatInt(number, 10) != *userID {
			return errors.New("用户 ID 必须是精确的正整数")
		}
		query = `SELECT id,username,role,enabled FROM users WHERE id=$1`
		value = number
	}
	if err := db.QueryRow(query, value).Scan(&target.ID, &target.Username, &target.Role, &target.Enabled); err != nil {
		return errors.New("找不到精确指定的用户")
	}
	return confirmMFAReset(os.Stdin, os.Stdout, &target, func() error { return service.ResetMFA(context.Background(), target.ID) })
}

func confirmMFAReset(input io.Reader, output io.Writer, target *auth.User, reset func() error) error {
	fmt.Fprintf(output, "目标 ID: %d\n用户名: %s\n管理员: %t\n将清除 TOTP、全部 Passkey、全部登录和待验证状态；保留密码、角色、授权和 GitHub 绑定。\n请输入完整目标用户名确认: ", target.ID, target.Username, target.Role == "admin")
	line, err := bufio.NewReader(input).ReadString('\n')
	if err != nil || strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r") != target.Username {
		return errors.New("确认不匹配，未重置")
	}
	if err := reset(); err != nil {
		return err
	}
	_, err = fmt.Fprintln(output, "MFA 已重置，请重新登录并绑定验证因素。")
	return err
}
