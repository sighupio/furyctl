// Copyright (c) 2017-present SIGHUP s.r.l All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package phases

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"

	"github.com/sirupsen/logrus"

	"github.com/sighupio/furyctl/internal/apis/kfd/v1alpha2/ekscluster/private"
	"github.com/sighupio/furyctl/internal/cluster"
	"github.com/sighupio/furyctl/internal/state"
	"github.com/sighupio/furyctl/internal/tool/terraform"
	"github.com/sighupio/furyctl/pkg/merge"
	templatex "github.com/sighupio/furyctl/pkg/template"
	yamlx "github.com/sighupio/furyctl/pkg/x/yaml"
)

var (
	errCastingEbsIamToStr         = errors.New("error casting ebs_csi_driver_iam_role_arn output to string")
	errCastingLbIamToStr          = errors.New("error casting load_balancer_controller_iam_role_arn output to string")
	errCastingClsAsIamToStr       = errors.New("error casting cluster_autoscaler_iam_role_arn output to string")
	errCastingDNSPvtIamToStr      = errors.New("error casting external_dns_private_iam_role_arn output to string")
	errCastingDNSPubIamToStr      = errors.New("error casting external_dns_public_iam_role_arn output to string")
	errCastingCertIamToStr        = errors.New("error casting cert_manager_iam_role_arn output to string")
	errCastingVelIamToStr         = errors.New("error casting velero_iam_role_arn output to string")
	errCastingAWSRoute53ZoneToStr = errors.New("error casting aws_route53_zone_public_id output to string")
)

type Distribution struct {
	*cluster.OperationPhase

	DryRun                             bool
	Force                              []string
	DistroPath                         string
	ConfigPath                         string
	InfrastructureTerraformOutputsPath string
	FuryctlConf                        private.EksclusterKfdV1Alpha2
	StateStore                         state.Storer
	TFRunner                           *terraform.Runner
}

type InjectType struct {
	Data private.SpecDistribution `json:"data"`
}

func (d *Distribution) PreparePreTerraform() (
	*merge.Merger,
	*merge.Merger,
	*templatex.Config,
	error,
) {
	if err := d.CreateRootFolder(); err != nil {
		return nil, nil, nil, fmt.Errorf("error creating distribution phase folder: %w", err)
	}

	furyctlMerger, err := d.CreateFuryctlMerger(
		d.DistroPath,
		d.ConfigPath,
		"kfd-v1alpha2",
		"ekscluster",
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("error creating furyctl merger: %w", err)
	}

	preTfMerger, err := d.injectDataPreTf(furyctlMerger)
	if err != nil {
		return nil, nil, nil, err
	}

	tfCfg, err := templatex.NewConfig(furyctlMerger, preTfMerger, []string{"manifests", "scripts", ".gitignore"})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("error creating template config: %w", err)
	}

	if err := d.CopyFromTemplate(
		tfCfg,
		"distribution",
		path.Join(d.DistroPath, "templates", cluster.OperationPhaseDistribution),
		d.Path,
		d.ConfigPath,
	); err != nil {
		return nil, nil, nil, fmt.Errorf("error copying from template: %w", err)
	}

	if err := d.CreateTerraformFolderStructure(); err != nil {
		return nil, nil, nil, fmt.Errorf("error creating distribution phase folder structure: %w", err)
	}

	return furyctlMerger, preTfMerger, &tfCfg, nil
}

func (d *Distribution) PreparePostTerraform(
	furyctlMerger *merge.Merger,
	preTfMerger *merge.Merger,
) (*templatex.Config, error) {
	postTfMerger, err := d.InjectDataPostTf(preTfMerger)
	if err != nil {
		return nil, err
	}

	mCfg, err := templatex.NewConfig(furyctlMerger, postTfMerger, []string{"terraform", ".gitignore"})
	if err != nil {
		return nil, fmt.Errorf("error creating template config: %w", err)
	}

	d.CopyPathsToConfig(&mCfg)

	mCfg.Data["checks"] = map[any]any{
		"storageClassAvailable": true,
	}

	mCfg.Data["options"]["replaceResources"] = cluster.IsForceEnabledForFeature(
		d.Force,
		cluster.ForceFeatureReplaceResources,
	)

	if err := d.CopyKFDToConfig(&mCfg, d.DistroPath); err != nil {
		return nil, fmt.Errorf("error copying kfd to config: %w", err)
	}

	if err = d.InjectStoredConfig(&mCfg); err != nil {
		return nil, fmt.Errorf("error injecting stored config: %w", err)
	}

	if err := d.CopyFromTemplate(
		mCfg,
		"distribution",
		path.Join(d.DistroPath, "templates", cluster.OperationPhaseDistribution),
		d.Path,
		d.ConfigPath,
	); err != nil {
		return nil, fmt.Errorf("error copying from template: %w", err)
	}

	return &mCfg, nil
}

func (d *Distribution) InjectStoredConfig(cfg *templatex.Config) error {
	storedCfg := map[any]any{}

	storedCfgStr, err := d.StateStore.GetConfig()
	if err != nil {
		logrus.Debugf("error while getting current config, skipping stored config injection: %s", err)

		return nil
	}

	if err = yamlx.UnmarshalV3(storedCfgStr, &storedCfg); err != nil {
		return fmt.Errorf("error while unmarshalling config file: %w", err)
	}

	cfg.Data["storedCfg"] = storedCfg

	return nil
}

func (d *Distribution) InjectDataPostTf(fMerger *merge.Merger) (*merge.Merger, error) {
	outputs, err := d.extractTfOutputs()
	if err != nil {
		return nil, err
	}

	injectData := InjectType{
		Data: private.SpecDistribution{
			Modules: private.SpecDistributionModules{
				Aws: &private.SpecDistributionModulesAws{
					EbsCsiDriver: private.SpecDistributionModulesAwsEbsCsiDriver{
						IamRoleArn: private.TypesAwsArn(outputs["ebs_csi_driver_iam_role_arn"]),
					},
					LoadBalancerController: private.SpecDistributionModulesAwsLoadBalancerController{
						IamRoleArn: private.TypesAwsArn(outputs["load_balancer_controller_iam_role_arn"]),
					},
					ClusterAutoscaler: private.SpecDistributionModulesAwsClusterAutoscaler{
						IamRoleArn: private.TypesAwsArn(outputs["cluster_autoscaler_iam_role_arn"]),
					},
				},
				Ingress: private.SpecDistributionModulesIngress{
					ExternalDns: private.SpecDistributionModulesIngressExternalDNS{
						PrivateIamRoleArn: private.TypesAwsArn(outputs["external_dns_private_iam_role_arn"]),
						PublicIamRoleArn:  private.TypesAwsArn(outputs["external_dns_public_iam_role_arn"]),
					},
					CertManager: private.SpecDistributionModulesIngressCertManager{
						ClusterIssuer: private.SpecDistributionModulesIngressCertManagerClusterIssuer{
							Route53: private.SpecDistributionModulesIngressClusterIssuerRoute53{
								IamRoleArn:   private.TypesAwsArn(outputs["cert_manager_iam_role_arn"]),
								HostedZoneId: outputs["aws_route53_zone_public_id"],
							},
						},
					},
				},
			},
		},
	}

	if d.FuryctlConf.Spec.Distribution.Modules.Dr.Type == "eks" {
		injectData.Data.Modules.Dr = private.SpecDistributionModulesDr{
			Velero: &private.SpecDistributionModulesDrVelero{
				Eks: private.SpecDistributionModulesDrVeleroEks{
					IamRoleArn: private.TypesAwsArn(outputs["velero_iam_role_arn"]),
				},
			},
		}
	}

	injectDataModel := merge.NewDefaultModelFromStruct(injectData, ".data", true)

	merger := merge.NewMerger(
		*fMerger.GetBase(),
		injectDataModel,
	)

	_, err = merger.Merge()
	if err != nil {
		return nil, fmt.Errorf("error merging furyctl config: %w", err)
	}

	return merger, nil
}

func (d *Distribution) injectDataPreTf(fMerger *merge.Merger) (*merge.Merger, error) {
	vpcID, err := d.extractVpcIDFromPrevPhases(fMerger)
	if err != nil {
		return nil, err
	}

	if vpcID == "" {
		return fMerger, nil
	}

	injectData := InjectType{
		Data: private.SpecDistribution{
			Modules: private.SpecDistributionModules{
				Ingress: private.SpecDistributionModulesIngress{
					Dns: &private.SpecDistributionModulesIngressDNS{
						Private: &private.SpecDistributionModulesIngressDNSPrivate{
							VpcId: vpcID,
						},
					},
				},
			},
		},
	}

	injectDataModel := merge.NewDefaultModelFromStruct(injectData, ".data", true)

	merger := merge.NewMerger(
		*fMerger.GetBase(),
		injectDataModel,
	)

	_, err = merger.Merge()
	if err != nil {
		return nil, fmt.Errorf("error merging furyctl config: %w", err)
	}

	return merger, nil
}

func (d *Distribution) extractVpcIDFromPrevPhases(fMerger *merge.Merger) (string, error) {
	vpcID := ""

	if infraOutJSON, err := os.ReadFile(path.Join(d.InfrastructureTerraformOutputsPath, "output.json")); err == nil {
		var infraOut terraform.OutputJSON

		if err := json.Unmarshal(infraOutJSON, &infraOut); err == nil {
			if infraOut["vpc_id"] != nil {
				vpcIDOut, ok := infraOut["vpc_id"].Value.(string)
				if !ok {
					return vpcID, ErrCastingVpcIDToStr
				}

				return vpcIDOut, nil
			}
		}
	}

	fModel := merge.NewDefaultModel((*fMerger.GetBase()).Content(), ".spec.kubernetes")

	kubeFromFuryctlConf, err := fModel.Get()
	if err != nil {
		return vpcID, fmt.Errorf("error getting kubernetes from furyctl config: %w", err)
	}

	vpcFromFuryctlConf, ok := kubeFromFuryctlConf["vpcId"].(string)
	if !ok && !d.DryRun {
		return vpcID, ErrCastingVpcIDToStr
	}

	return vpcFromFuryctlConf, nil
}

func (d *Distribution) extractTfOutputs() (map[string]string, error) {
	arns := map[string]string{}

	out, err := d.TFRunner.Output()
	if err != nil {
		return nil, fmt.Errorf("error getting terraform output: %w", err)
	}

	ebsCsiDriverArn, ok := out["ebs_csi_driver_iam_role_arn"]
	if ok {
		arns["ebs_csi_driver_iam_role_arn"], ok = ebsCsiDriverArn.Value.(string)
		if !ok {
			return nil, errCastingEbsIamToStr
		}
	}

	loadBalancerControllerArn, ok := out["load_balancer_controller_iam_role_arn"]
	if ok {
		arns["load_balancer_controller_iam_role_arn"], ok = loadBalancerControllerArn.Value.(string)
		if !ok {
			return nil, errCastingLbIamToStr
		}
	}

	clusterAutoscalerArn, ok := out["cluster_autoscaler_iam_role_arn"]
	if ok {
		arns["cluster_autoscaler_iam_role_arn"], ok = clusterAutoscalerArn.Value.(string)
		if !ok {
			return nil, errCastingClsAsIamToStr
		}
	}

	externalDNSPrivateArn, ok := out["external_dns_private_iam_role_arn"]
	if ok {
		arns["external_dns_private_iam_role_arn"], ok = externalDNSPrivateArn.Value.(string)
		if !ok {
			return nil, errCastingDNSPvtIamToStr
		}
	}

	externalDNSPublicArn, ok := out["external_dns_public_iam_role_arn"]
	if ok {
		arns["external_dns_public_iam_role_arn"], ok = externalDNSPublicArn.Value.(string)
		if !ok {
			return nil, errCastingDNSPubIamToStr
		}
	}

	certManagerArn, ok := out["cert_manager_iam_role_arn"]
	if ok {
		arns["cert_manager_iam_role_arn"], ok = certManagerArn.Value.(string)
		if !ok {
			return nil, errCastingCertIamToStr
		}
	}

	veleroArn, ok := out["velero_iam_role_arn"]
	if ok {
		arns["velero_iam_role_arn"], ok = veleroArn.Value.(string)
		if !ok {
			return nil, errCastingVelIamToStr
		}
	}

	awsRoute53ZonePublicID, ok := out["aws_route53_zone_public_id"]
	if ok {
		arns["aws_route53_zone_public_id"], ok = awsRoute53ZonePublicID.Value.(string)
		if !ok {
			return nil, errCastingAWSRoute53ZoneToStr
		}
	}

	return arns, nil
}
