// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package vpn

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"time"

	"github.com/shirou/gopsutil/v3/process"
	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/private"
	"github.com/sighupio/furyctl/internal/tool/awscli"
	"github.com/sighupio/furyctl/internal/tool/furyagent"
	"github.com/sighupio/furyctl/internal/tool/openvpn"
	"github.com/sighupio/furyctl/internal/vpnpki"
	execx "github.com/sighupio/furyctl/internal/x/exec"
	osx "github.com/sighupio/furyctl/internal/x/os"
	statusx "github.com/sighupio/furyctl/internal/x/status"
)

var (
	ErrAutoConnectWithoutVpn = errors.New("autoconnect is not supported without a VPN configuration")
	ErrReadStdin             = errors.New("error reading from stdin")
	ErrNativeSourceNotSet    = errors.New("native VPN management requires the infrastructure state")
)

type Connector struct {
	clusterName string
	certDir     string
	autoconnect bool
	skip        bool
	config      *private.SpecInfrastructureVpn
	ovRunner    *openvpn.Runner
	faRunner    *furyagent.Runner
	awsRunner   *awscli.Runner
	workDir     string

	// Native is true when the distribution pins no furyagent, and furyctl manages the PKI itself.
	native       bool
	nativeSource NativeSource
	now          func() time.Time
}

func NewConnector(
	clusterName,
	certDir,
	binPath,
	faVersion string,
	autoconnect,
	skip bool,
	config *private.SpecInfrastructureVpn,
) (*Connector, error) {
	executor := execx.NewStdExecutor()

	wd, err := os.Getwd()
	if err != nil {
		return nil, fmt.Errorf("error getting current working directory: %w", err)
	}

	c := &Connector{
		clusterName: clusterName,
		certDir:     certDir,
		autoconnect: autoconnect,
		skip:        skip,
		config:      config,
		ovRunner: openvpn.NewRunner(executor, openvpn.Paths{
			WorkDir: wd,
			Openvpn: "openvpn",
		}),
		awsRunner: awscli.NewRunner(
			execx.NewStdExecutor(),
			awscli.Paths{
				Awscli:  "aws",
				WorkDir: certDir,
			},
		),
		workDir: wd,
		native:  faVersion == "",
		now:     time.Now,
	}

	// The furyagent runner only for the distributions that pin it (FeatureNativeVPN off).
	if !c.native {
		c.faRunner = furyagent.NewRunner(executor, furyagent.Paths{
			Furyagent: path.Join(binPath, "furyagent", faVersion, "furyagent"),
			WorkDir:   certDir,
		})
	}

	return c, nil
}

// IsNative reports whether furyctl manages the VPN PKI itself, without furyagent.
func (v *Connector) IsNative() bool {
	return v.native
}

// SetNativeSource sets where the native flow gets the PKI manager and the VPN servers.
func (v *Connector) SetNativeSource(source NativeSource) {
	v.nativeSource = source
}

// AWSRunner is the AWS CLI runner of the connector, for the native source.
func (v *Connector) AWSRunner() *awscli.Runner {
	return v.awsRunner
}

func (v *Connector) Connect() error {
	if err := v.ValidateConfig(); err != nil {
		return err
	}

	if v.autoconnect {
		vpn, pid, err := v.checkExistingOpenVPN()
		if err != nil {
			return err
		}

		if vpn && !v.skip {
			if err := v.promptAutoConnect(pid); err != nil {
				return err
			}
		}

		return v.startOpenVPN()
	}

	if !v.skip {
		return v.prompt()
	}

	return nil
}

// ValidateConfig returns an error when auto-connect is requested but no VPN is configured, since
// there would be nothing to connect to. Connect calls it, and the creator/deleter call it early so
// the misconfiguration fails fast instead of deep inside a phase or being silently ignored.
func (v *Connector) ValidateConfig() error {
	if v.autoconnect && !v.IsConfigured() {
		return ErrAutoConnectWithoutVpn
	}

	return nil
}

func (v *Connector) GenerateCertificates() error {
	if v.native {
		return v.generateNative(context.Background())
	}

	opvnCertPath := filepath.Join(v.certDir, v.clusterName+".ovpn")

	if _, err := os.Stat(opvnCertPath); os.IsNotExist(err) {
		logrus.Info("Generating VPN client certificate...")

		out, err := v.faRunner.ConfigOpenvpnClient(v.clusterName)
		if err != nil {
			return fmt.Errorf("error configuring openvpn client: %w", err)
		}

		if err := v.writeOVPNFileToDisk(v.clusterName, out.Bytes()); err != nil {
			return err
		}

		if err := v.copyOpenvpnToWorkDir(v.clusterName); err != nil {
			return fmt.Errorf("error copying openvpn file to workdir: %w", err)
		}
	}

	return nil
}

func (v *Connector) IsConfigured() bool {
	return v.config.IsConfigured()
}

func (v *Connector) GetKillMessage() (string, error) {
	endVpnMsg := "Please remember to kill the VPN connection when you finish doing operations on the cluster"

	if !v.autoconnect {
		return endVpnMsg, nil
	}

	killMsg := "killall openvpn"

	isRoot, err := osx.IsRoot()
	if err != nil {
		return "", fmt.Errorf("error while checking if user is root: %w", err)
	}

	if !isRoot {
		killMsg = "sudo " + killMsg
	}

	return fmt.Sprintf("%s, you can do it with the following command: '%s'", endVpnMsg, killMsg), nil
}

func (v *Connector) copyOpenvpnToWorkDir(clientName string) error {
	currentDir, err := os.Getwd()
	if err != nil {
		return fmt.Errorf("error getting current dir: %w", err)
	}

	ovpnFileName := clientName + ".ovpn"

	ovpnPath, err := filepath.Abs(path.Join(v.certDir, ovpnFileName))
	if err != nil {
		return fmt.Errorf("error getting ovpn absolute path: %w", err)
	}

	ovpnFile, err := os.ReadFile(ovpnPath)
	if err != nil {
		return fmt.Errorf("error reading ovpn file: %w", err)
	}

	err = vpnpki.WriteProfile(path.Join(currentDir, ovpnFileName), ovpnFile)
	if err != nil {
		return fmt.Errorf("error writing ovpn file: %w", err)
	}

	return nil
}

func (*Connector) checkExistingOpenVPN() (bool, int32, error) {
	processes, err := process.Processes()
	if err != nil {
		return false, 0, fmt.Errorf("error getting processes: %w", err)
	}

	for _, p := range processes {
		name, _ := p.Name() //nolint: errcheck // we don't care about the error here

		if name == "openvpn" {
			return true, p.Pid, nil
		}
	}

	return false, 0, nil
}

func (v *Connector) startOpenVPN() error {
	connectMsg := "Connecting to the VPN"

	isRoot, err := osx.IsRoot()
	if err != nil {
		return fmt.Errorf("error while checking if user is root: %w", err)
	}

	if !isRoot {
		connectMsg += ", you will be asked for your SUDO password"
	}

	logrus.Infof("%s...", connectMsg)

	if err := v.ovRunner.Connect(v.clusterName); err != nil {
		return fmt.Errorf("error connecting to VPN: %w", err)
	}

	return nil
}

func (*Connector) promptAutoConnect(pid int32) error {
	logrus.Warnf("Found an openvpn process running with PID %d,"+
		" continuing will start another openvpn process and VPN connection in consequence.\n", pid)

	logrus.Info("Press ENTER to continue or CTRL-C to abort...")

	statusx.Question("Press ENTER to continue")

	if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
		return fmt.Errorf("%w: %v", ErrReadStdin, err)
	}

	statusx.Resume()

	return nil
}

func (v *Connector) prompt() error {
	connectMsg := "Please connect to the VPN before continuing"

	certPath := filepath.Join(v.workDir, v.clusterName+".ovpn")

	if v.IsConfigured() {
		isRoot, err := osx.IsRoot()
		if err != nil {
			return fmt.Errorf("error while checking if user is root: %w", err)
		}

		vpnConnectCmd := fmt.Sprintf("openvpn --config %s --daemon", certPath)

		if !isRoot {
			vpnConnectCmd = "sudo " + vpnConnectCmd
		}

		connectMsg = fmt.Sprintf(
			"%s, you can find the configuration file in %s and connect to the VPN by running the command "+
				"'%s' or using your VPN client of choice.",
			connectMsg,
			certPath,
			vpnConnectCmd,
		)
	}

	logrus.Info(connectMsg)

	logrus.Info("Press ENTER when you are ready to continue...")

	statusx.Question("Press ENTER to continue")

	if _, err := bufio.NewReader(os.Stdin).ReadBytes('\n'); err != nil {
		return fmt.Errorf("%w: %v", ErrReadStdin, err)
	}

	statusx.Resume()

	return nil
}

func (v *Connector) writeOVPNFileToDisk(certName string, cert []byte) error {
	err := vpnpki.WriteProfile(filepath.Join(v.certDir, certName+".ovpn"), cert)
	if err != nil {
		return fmt.Errorf("error writing openvpn file to disk: %w", err)
	}

	return nil
}

// generateNative makes sure the server PKI is in the bucket, warns when the server certificate is about
// to expire, and writes the cluster's client profile if it is missing, as the furyagent flow does.
func (v *Connector) generateNative(ctx context.Context) error {
	if v.nativeSource == nil {
		return ErrNativeSourceNotSet
	}

	manager, servers, err := v.nativeSource(ctx)
	if err != nil {
		return fmt.Errorf("error while reading the VPN configuration: %w", err)
	}

	created, err := manager.EnsureServerPKI(ctx)
	if err != nil {
		return fmt.Errorf("error while preparing the VPN PKI: %w", err)
	}

	if created {
		logrus.Info("VPN server certificates created, the VPN instances will pick them up within 5 minutes")
	}

	v.warnServerExpiry(ctx, manager)

	ovpnPath := filepath.Join(v.certDir, v.clusterName+".ovpn")

	if _, err := os.Stat(ovpnPath); !os.IsNotExist(err) {
		return nil
	}

	logrus.Info("Generating VPN client certificate...")

	bundle, err := manager.ClientMaterial(ctx, v.clusterName)
	if err != nil {
		return fmt.Errorf("error while creating the VPN client certificate: %w", err)
	}

	profile, err := vpnpki.RenderProfile(servers, bundle)
	if err != nil {
		return fmt.Errorf("error while creating the VPN profile: %w", err)
	}

	if err := v.writeOVPNFileToDisk(v.clusterName, profile); err != nil {
		return err
	}

	if err := v.copyOpenvpnToWorkDir(v.clusterName); err != nil {
		return fmt.Errorf("error copying openvpn file to workdir: %w", err)
	}

	return nil
}

func (v *Connector) warnServerExpiry(ctx context.Context, manager *vpnpki.Manager) {
	notAfter, err := manager.ServerNotAfter(ctx)
	if err != nil {
		logrus.Debugf("cannot read the VPN server certificate expiry: %v", err)

		return
	}

	if notAfter.Sub(v.now()) < ServerCertWarning {
		logrus.Warnf(
			"The VPN server certificate expires on %s, renew it with 'furyctl renew vpn-server-certificate'",
			notAfter.Format(time.DateOnly),
		)
	}
}
