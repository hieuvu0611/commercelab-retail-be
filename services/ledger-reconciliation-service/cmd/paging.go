package main

import (
	"math"
	"net/http"
	"strconv"

	"github.com/hieuvu0611/commercelab-retail-be/pkg/response"
)

const defaultPageSize = 50

type pageRequest struct {
	limit  int
	offset int
}

func readPageRequest(r *http.Request) pageRequest {
	query := r.URL.Query()
	request := pageRequest{limit: defaultPageSize}
	if limit, err := strconv.Atoi(query.Get("limit")); err == nil && limit > 0 {
		request.limit = limit
	}
	if offset, err := strconv.Atoi(query.Get("offset")); err == nil && offset >= 0 {
		request.offset = offset
	}
	if page, err := strconv.Atoi(query.Get("page")); err == nil && page > 0 {
		request.offset = math.MaxInt
		if page-1 <= math.MaxInt/request.limit {
			request.offset = (page - 1) * request.limit
		}
	}
	return request
}

func (p pageRequest) metadata(total int) *response.Metadata {
	return &response.Metadata{
		Total:     int64(total),
		Page:      p.offset/p.limit + 1,
		PageCount: (total + p.limit - 1) / p.limit,
		Limit:     p.limit,
	}
}
