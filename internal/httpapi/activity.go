package httpapi

import (
	"net/http"

	"github.com/lgblaumeiser/ProjectTimeManager2.Go/internal/domain"
)

type activityResponse struct {
	ID           int64  `json:"id"`
	ProjectName  string `json:"projectName"`
	ActivityName string `json:"activityName"`
	ProjectID    string `json:"projectId"`
	ActivityID   string `json:"activityId"`
	Hidden       bool   `json:"hidden"`
}

func activityJSON(value domain.Activity) activityResponse {
	return activityResponse{value.ID, value.ProjectName, value.ActivityName, value.ProjectID, value.ActivityID, value.Hidden}
}

func (api *router) listActivities(writer http.ResponseWriter, request *http.Request) {
	value, present, err := queryValue(request, "hidden", false)
	if err != nil || (present && value != "true" && value != "false") {
		writeError(writer, domain.ErrValidation)
		return
	}
	activities, err := api.activities.List(request.Context(), principal(request), value == "true")
	if err != nil {
		writeError(writer, err)
		return
	}
	result := make([]activityResponse, 0, len(activities))
	for _, value := range activities {
		result = append(result, activityJSON(value))
	}
	writeJSON(writer, http.StatusOK, result)
}

func (api *router) getActivity(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.activities.Get(request.Context(), principal(request), id)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, activityJSON(value))
}

func activityPatch(request *http.Request, create bool) (domain.ActivityPatch, error) {
	var patch domain.ActivityPatch
	allowed := []string{"projectName", "activityName", "projectId", "activityId"}
	if !create {
		allowed = append(allowed, "hidden")
	}
	fields, err := decodeObject(request, create, allowed...)
	if err != nil || len(fields) == 0 {
		return patch, domain.ErrValidation
	}
	patch.ProjectName.Value, patch.ProjectName.Set, err = field[string](fields, "projectName", create)
	if err != nil {
		return patch, err
	}
	patch.ActivityName.Value, patch.ActivityName.Set, err = field[string](fields, "activityName", create)
	if err != nil {
		return patch, err
	}
	patch.ProjectID.Value, patch.ProjectID.Set, err = field[string](fields, "projectId", create)
	if err != nil {
		return patch, err
	}
	patch.ActivityID.Value, patch.ActivityID.Set, err = field[string](fields, "activityId", create)
	if err != nil {
		return patch, err
	}
	patch.Hidden.Value, patch.Hidden.Set, err = field[bool](fields, "hidden", false)
	return patch, err
}

func (api *router) createActivity(writer http.ResponseWriter, request *http.Request) {
	patch, err := activityPatch(request, true)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.activities.Create(request.Context(), principal(request), domain.Activity{ProjectName: patch.ProjectName.Value, ActivityName: patch.ActivityName.Value, ProjectID: patch.ProjectID.Value, ActivityID: patch.ActivityID.Value})
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusCreated, activityJSON(value))
}

func (api *router) changeActivity(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err != nil {
		writeError(writer, err)
		return
	}
	patch, err := activityPatch(request, false)
	if err != nil {
		writeError(writer, err)
		return
	}
	value, err := api.activities.Change(request.Context(), principal(request), id, patch)
	if err != nil {
		writeError(writer, err)
		return
	}
	writeJSON(writer, http.StatusOK, activityJSON(value))
}

func (api *router) deleteActivity(writer http.ResponseWriter, request *http.Request) {
	id, err := pathID(request)
	if err == nil {
		err = api.activities.Delete(request.Context(), principal(request), id)
	}
	if err != nil {
		writeError(writer, err)
		return
	}
	writer.WriteHeader(http.StatusNoContent)
}
