//go:build !windows

package storage

import (
	"encoding/json"
	"errors"

	"github.com/egoist/mygo"

	"oss-studio/internal/models"
)

var secretStore = mygo.Secrets.Service("OSS-Studio")

// LoadCredential loads the AccessKey pair from the system keychain (macOS Keychain / Secret Service).
func LoadCredential(bucketID string) (*models.StoredCredential, error) {
	raw, err := secretStore.Get(bucketID)
	if err != nil {
		if errors.Is(err, mygo.ErrSecretNotFound) {
			return nil, nil
		}
		return nil, err
	}
	var cred models.StoredCredential
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, err
	}
	return &cred, nil
}

// SaveCredential writes the AccessKey pair into the system keychain.
func SaveCredential(bucketID string, cred models.CredentialInput) error {
	raw, err := json.Marshal(models.StoredCredential{
		AccessKeyID:     cred.AccessKeyID,
		AccessKeySecret: cred.AccessKeySecret,
	})
	if err != nil {
		return err
	}
	return secretStore.Set(bucketID, raw)
}

// DeleteCredential removes the AccessKey pair from the system keychain.
func DeleteCredential(bucketID string) error {
	err := secretStore.Delete(bucketID)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return nil
	}
	return err
}

// RequireCredential loads credentials for bucketID or returns a user-facing error.
func RequireCredential(bucketID string) (models.StoredCredential, error) {
	cred, err := LoadCredential(bucketID)
	if err != nil {
		return models.StoredCredential{}, err
	}
	if cred == nil {
		return models.StoredCredential{}, errors.New("未找到 AccessKey，请重新编辑资源桶凭据")
	}
	return *cred, nil
}
