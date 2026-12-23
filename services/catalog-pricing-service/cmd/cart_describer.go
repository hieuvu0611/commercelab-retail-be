package main

import (
	"context"
	"errors"

	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/cart"
	"github.com/hieuvu0611/commercelab-retail-be/services/catalog-pricing-service/internal/domain"
)

type cartDescriber struct {
	products *domain.ProductService
	images   *domain.ImageService
}

func (d cartDescriber) Describe(ctx context.Context, skuID string) (cart.Description, error) {
	sku, product, err := d.products.SKUWithProduct(ctx, skuID)
	if errors.Is(err, domain.ErrSKUNotFound) || errors.Is(err, domain.ErrProductNotFound) {
		return cart.Description{}, nil
	}
	if err != nil {
		return cart.Description{}, err
	}
	description := cart.Description{ProductID: product.ID, Slug: product.Slug, Attributes: sku.Attributes}
	if len(product.Images) > 0 {
		description.ImageURL = d.images.WithURLs(ctx, product.Images[:1])[0].URL
	}
	return description, nil
}
