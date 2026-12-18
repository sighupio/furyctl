#!/usr/bin/env sh

set -e

terraformbin="{{ .paths.terraform }}"

# Backup the infrastructure state before removing furyagent from the VPN module
{{- $stateConfig := dict }}
{{- if index .spec.toolsConfiguration "opentofu" }}
  {{- $stateConfig = .spec.toolsConfiguration.opentofu.state.s3 }}
{{- else }}
  {{- $stateConfig = .spec.toolsConfiguration.terraform.state.s3 }}
{{- end }}

s3bucket="{{ $stateConfig.bucketName }}"
s3keyprefix="{{ $stateConfig.keyPrefix }}"
s3region="{{ $stateConfig.region }}"
timestamp=$(date +%s)

echo "Backing up infrastructure terraform state to S3..."

aws s3 cp s3://${s3bucket}/${s3keyprefix}/infrastructure.json s3://${s3bucket}/${s3keyprefix}/infrastructure.${timestamp}.bkp --region ${s3region}

echo "Infrastructure state backed up to s3://${s3bucket}/${s3keyprefix}/infrastructure.${timestamp}.bkp"

# installer-eks v4.0.0 creates the new VPN instances before destroying the old ones, which depend on
# the furyagent IAM user that the same plan destroys, so the plan would stop with a dependency cycle.
# Delete the furyagent IAM user from AWS first, then remove it and the resources that ran furyagent
# from the state, as the v3.x to v4.0.0 upgrade guide of installer-eks does by hand.
# It reads and checks everything it needs from the state, and checks that the AWS credentials belong
# to the account of the state, before deleting anything. It deletes from AWS before touching the
# state, and it can run again if it stops halfway.

cd terraform

TF="$terraformbin"

# The resources of v3.x that exist only for furyagent.
FURYAGENT_RESOURCES="aws_iam_access_key.furyagent aws_iam_policy_attachment.furyagent aws_iam_policy.furyagent
aws_iam_user.furyagent local_file.furyagent local_file.sshkeys null_resource.init null_resource.ssh_users
null_resource.download_furyagent[0]"

# fail prints the reason and stops the script.
fail() {
  echo "error: $*" >&2
  exit 1
}

# in_state tells whether an address is in the state.
in_state() {
  printf '%s\n' "$state_list" | grep -Fxq "$1"
}

# attribute prints an attribute of a resource from the state, and stops the script when the resource
# cannot be read or the attribute does not match the pattern it must have.
attribute() {
  shown=$("$TF" state show -no-color "$1") || fail "cannot read $1 from the state"
  value=$(printf '%s\n' "$shown" | sed -n "s/^    $2 *= *\"\(.*\)\"$/\1/p" | head -n 1)
  printf '%s\n' "$value" | grep -Eqx "$3" || fail "unexpected $2 \"$value\" of $1 in the state"
  printf '%s\n' "$value"
}

# aws_iam runs an aws iam command and takes an entity that no longer exists as already deleted.
aws_iam() {
  if out=$(aws iam "$@" 2>&1); then
    printf '%s' "$out"
    return 0
  fi

  case $out in
    *NoSuchEntity*) echo "  already deleted" >&2 ;;
    *) fail "aws iam $1 failed: $out" ;;
  esac
}

state_list=$("$TF" state list) || fail "cannot list the state"

# Every vpn module in the state has the VPN bucket, which the upgrade keeps.
modules=$(printf '%s\n' "$state_list" | sed -n 's/\.aws_s3_bucket\.furyagent$//p')

if [ -z "$modules" ]; then
  echo "No vpn module found in the state, nothing to do"
  exit 0
fi


for module in $modules; do
  found=no

  for resource in $FURYAGENT_RESOURCES; do
    if in_state "$module.$resource"; then
      found=yes
    fi
  done

  if [ "$found" = no ]; then
    echo "No furyagent resource left in $module"
    continue
  fi

  echo "Removing furyagent from $module"

  # Read and check everything before deleting anything.
  user=""
  key_id=""
  policy=""
  account=""

  if in_state "$module.aws_iam_user.furyagent"; then
    user=$(attribute "$module.aws_iam_user.furyagent" name '[A-Za-z0-9+=,.@_-]+')
    user_arn=$(attribute "$module.aws_iam_user.furyagent" arn 'arn:aws[a-z-]*:iam::[0-9]{12}:user/.+')
    account=$(printf '%s\n' "$user_arn" | cut -d: -f5)
  fi

  if in_state "$module.aws_iam_access_key.furyagent"; then
    key_id=$(attribute "$module.aws_iam_access_key.furyagent" id 'AKIA[A-Z0-9]{12,}')
  fi

  if in_state "$module.aws_iam_policy.furyagent"; then
    policy=$(attribute "$module.aws_iam_policy.furyagent" arn 'arn:aws[a-z-]*:iam::[0-9]{12}:policy/.+')
    account=${account:-$(printf '%s\n' "$policy" | cut -d: -f5)}
  fi

  files=""

  for resource in local_file.furyagent local_file.sshkeys; do
    if in_state "$module.$resource"; then
      files="$files $(attribute "$module.$resource" filename '.+')"
    fi
  done

  if [ -n "$account" ]; then
    current=$(aws sts get-caller-identity --query Account --output text) || fail "cannot read the identity of the AWS credentials"

    if [ "$current" != "$account" ]; then
      fail "the AWS credentials belong to account $current, while the furyagent resources of $module are in account $account"
    fi
  fi

  if [ -n "$user" ] && [ -n "$key_id" ]; then
    echo "Deleting the access key $key_id of $user"
    aws_iam delete-access-key --user-name "$user" --access-key-id "$key_id" >/dev/null
  fi

  if [ -n "$policy" ]; then
    echo "Deleting the policy $policy"

    if [ -n "$user" ]; then
      aws_iam detach-user-policy --user-name "$user" --policy-arn "$policy" >/dev/null
    fi

    # A policy can be deleted only when it has no version other than the default one.
    versions=$(aws_iam list-policy-versions --policy-arn "$policy" \
      --query 'Versions[?!IsDefaultVersion].VersionId' --output text)

    for version in $versions; do
      aws_iam delete-policy-version --policy-arn "$policy" --version-id "$version" >/dev/null
    done

    aws_iam delete-policy --policy-arn "$policy" >/dev/null
  fi

  if [ -n "$user" ]; then
    echo "Deleting the IAM user $user"
    aws_iam delete-user --user-name "$user" >/dev/null
  fi

  for resource in $FURYAGENT_RESOURCES; do
    if in_state "$module.$resource"; then
      "$TF" state rm -no-color "$module.$resource"
    fi
  done

  for file in $files; do
    rm -f "$file"
  done
done

echo "Done, the plan of the upgrade can now replace the VPN instances"
