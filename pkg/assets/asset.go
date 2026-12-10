package assets

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/cozy/cozy-stack/pkg/assets/dynamic"
	"github.com/cozy/cozy-stack/pkg/assets/model"
	"github.com/cozy/cozy-stack/pkg/assets/statik"
	"github.com/cozy/cozy-stack/pkg/config/config"
	"github.com/cozy/cozy-stack/pkg/i18n"
	"github.com/cozy/cozy-stack/pkg/logger"
)

// Get looks for an asset. It tries in this order:
// 1. A dynamic asset for the given context
// 2. A dynamic asset for the default context
// 3. A static asset.
func Get(name, context string) (*model.Asset, bool) {
	if context == "" {
		context = config.DefaultInstanceContext
	}

	// Check if a dynamic asset is existing
	dynAsset, err := dynamic.GetAsset(context, name)
	if err == nil {
		return dynAsset, true
	}
	if !errors.Is(err, dynamic.ErrDynAssetNotFound) {
		logger.WithNamespace("asset").Errorf("Error while retreiving dynamic asset: %s", err)
	}

	if context != config.DefaultInstanceContext {
		dynAsset, err = dynamic.GetAsset(config.DefaultInstanceContext, name)
		if err == nil {
			return dynAsset, true
		}
	}

	// If asset was not found, try to retrieve it from static assets
	asset := statik.GetAsset(name)
	if asset == nil {
		return nil, false
	}
	return asset, true
}

// Head does the same job as Get, but the returned model.Asset can have no body
// data. It allows to use a cache for it.
func Head(name, context string) (*model.Asset, bool) {
	if context == "" {
		context = config.DefaultInstanceContext
	}
	key := fmt.Sprintf("dyn-assets:%s/%s", context, name)
	cache := config.GetConfig().CacheStorage
	if data, ok := cache.Get(key); ok {
		if len(data) == 0 {
			return nil, false
		}
		asset := &model.Asset{}
		if err := json.Unmarshal(data, asset); err == nil {
			return asset, true
		}
	}
	asset, ok := Get(name, context)
	if !ok {
		// A missing asset is cached as an empty value, for a shorter time as
		// the miss may come from an error of the storage.
		cache.Set(key, []byte{}, time.Hour)
		return nil, false
	}
	if data, err := json.Marshal(asset); err == nil {
		cache.Set(key, data, 24*time.Hour)
	}
	return asset, true
}

// Add adds dynamic assets
func Add(options []model.AssetOption) error {
	err := dynamic.RegisterCustomExternals(options, 0)
	if err == nil {
		for _, opt := range options {
			clearHead(opt.Name, opt.Context)
		}
	}
	return err
}

// Remove removes an asset
// Note: Only dynamic assets can be removed
func Remove(name, context string) error {
	err := dynamic.RemoveAsset(context, name)
	if err == nil {
		clearHead(name, context)
	}
	return err
}

// clearHead forgets what Head has cached for an asset. The default context is
// the fallback of the other ones, so a change there clears the asset for all
// the contexts.
func clearHead(name, context string) {
	cache := config.GetConfig().CacheStorage
	if context != config.DefaultInstanceContext {
		cache.Clear(fmt.Sprintf("dyn-assets:%s/%s", context, name))
		return
	}
	for _, key := range cache.Keys("dyn-assets:") {
		if strings.HasSuffix(key, "/"+name) {
			cache.Clear(key)
		}
	}
}

// List returns a map containing all the existing assets (statik & dynamic)
// Each map key represents the context
func List() (map[string][]*model.Asset, error) {
	assetsMap := make(map[string][]*model.Asset)

	defctx := config.DefaultInstanceContext

	// Get dynamic assets
	dynAssets, err := dynamic.ListAssets()
	if err != nil {
		return nil, err
	}
	for ctx, assets := range dynAssets {
		assetsMap[ctx] = append(assetsMap[ctx], assets...)
	}

	// Get statik assets
	statik.Foreach(func(name string, f *model.Asset) {
		for _, asset := range assetsMap[defctx] {
			if asset.Name == f.Name {
				return
			}
		}
		assetsMap[defctx] = append(assetsMap[defctx], f)
	})

	return assetsMap, nil
}

// Open returns a bytes.Reader for an asset in the given context, or the
// default context if no context is given.
func Open(name string, context string) (*bytes.Reader, error) {
	f, ok := Get(name, context)
	if ok {
		return f.Reader(), nil
	}
	return nil, os.ErrNotExist
}

// LoadContextualizedLocale loads the translations dictionary from dynamic
// assets for the given locale and context.
func LoadContextualizedLocale(context, locale string) {
	name := "/locales/" + locale + ".po"
	asset, ok := Head(name, context)
	if !ok || asset.Context != context {
		return
	}
	f, err := Open(name, context)
	if err != nil {
		return
	}
	buf, err := io.ReadAll(f)
	if err == nil {
		i18n.LoadLocale(locale, context, buf)
	}
}
