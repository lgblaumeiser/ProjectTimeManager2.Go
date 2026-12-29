package httpapi

import (
	"net/http"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/analysis"
	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

func (api *router) runAnalysis(writer http.ResponseWriter, request *http.Request) {
	analyzer := request.PathValue("analyzer")
	if analyzer != "hours" && analyzer != "activities" && analyzer != "projects" {
		writeError(writer, domain.ErrValidation)
		return
	}
	startText, _, err := queryValue(request, "startdate", true)
	if err != nil {
		writeError(writer, err)
		return
	}
	start, err := domain.ParseDate(startText)
	if err != nil {
		writeError(writer, err)
		return
	}
	endText, present, err := queryValue(request, "enddate", false)
	if err != nil {
		writeError(writer, err)
		return
	}
	if !present {
		writeError(writer, analysis.ErrUndecided)
		return
	}
	end, err := domain.ParseDate(endText)
	if err != nil {
		writeError(writer, err)
		return
	}
	result, err := api.analysis.Run(request.Context(), principal(request), analyzer, start, end)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, result)
}
