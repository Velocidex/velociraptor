package api

import (
	"fmt"
	"io"
	"net/http"
	"path"

	"www.velocidex.com/golang/velociraptor/acls"
	"www.velocidex.com/golang/velociraptor/api/authenticators"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	api_utils "www.velocidex.com/golang/velociraptor/api/utils"
	artifacts_proto "www.velocidex.com/golang/velociraptor/artifacts/proto"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/file_store"
	"www.velocidex.com/golang/velociraptor/grpc_client"
	"www.velocidex.com/golang/velociraptor/json"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/paths"
	"www.velocidex.com/golang/velociraptor/services"
	"www.velocidex.com/golang/velociraptor/utils"
)

var (
	ToolError = utils.Wrap(utils.PermissionDenied,
		"User is not allowed to upload tools.")
)

func toolUploadHandler(
	config_obj *config_proto.Config,
	api_client_factory grpc_client.APIClientFactory,
) http.Handler {
	return api_utils.HandlerFunc(nil,
		func(w http.ResponseWriter, r *http.Request) {
			defer utils.CheckForPanic("toolUploadHandler")

			org_id := authenticators.GetOrgIdFromRequest(r)
			org_manager, err := services.GetOrgManager()
			if err != nil {
				returnError(config_obj, w, http.StatusUnauthorized, err)
				return
			}

			org_config_obj, err := org_manager.GetOrgConfig(org_id)
			if err != nil {
				returnError(org_config_obj, w, http.StatusUnauthorized, err)
				return
			}

			// Check for acls
			userinfo := GetUserInfo(r.Context(), org_config_obj)
			permissions := acls.ARTIFACT_WRITER
			perm, err := services.CheckAccess(org_config_obj, userinfo.Name, permissions)
			if !perm || err != nil {
				returnError(config_obj, w, http.StatusUnauthorized, ToolError)
				return
			}

			// Parse our multipart form, 10 << 20 specifies a maximum
			// upload of 10 MB files.
			err = r.ParseMultipartForm(10 << 25)
			if err != nil {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}
			defer func() {
				err := r.MultipartForm.RemoveAll()
				if err != nil {
					logger := logging.GetLogger(org_config_obj, &logging.FrontendComponent)
					logger.Error("toolUploadHandler MultipartForm.RemoveAll: %v", err)
				}
			}()

			tool := &artifacts_proto.Tool{}
			params, pres := r.Form["_params_"]
			if !pres || len(params) != 1 {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}

			err = json.Unmarshal([]byte(params[0]), tool)
			if err != nil {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}

			// FormFile returns the first file for the given key `myFile`
			// it also returns the FileHeader so we can get the Filename,
			// the Header and the size of the file
			file, handler, err := r.FormFile("file")
			if err != nil {
				returnError(org_config_obj, w, 403, utils.InvalidArgError)
				return
			}
			defer file.Close()

			tool.Filename = path.Base(handler.Filename)
			tool.ServeLocally = true

			inventory, err := services.GetInventory(org_config_obj)
			if err != nil {
				returnError(config_obj, w, http.StatusInternalServerError, err)
				return
			}

			ctx := r.Context()
			err = inventory.AddTool(ctx, org_config_obj, tool,
				services.ToolOptions{
					AdminOverride: true,
				})
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}

			writer, err := inventory.WriteTool(ctx, org_config_obj,
				tool.Name, tool.Version)
			if err != nil {
				returnError(config_obj, w, http.StatusInternalServerError, err)
				return
			}

			_, err = utils.Copy(ctx, writer, file)
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}
			writer.Close()

			// Now materialize the tool
			tool, err = inventory.GetToolInfo(
				r.Context(), org_config_obj, tool.Name, tool.Version)
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}

			serialized, _ := json.Marshal(tool)
			_, err = w.Write(serialized)
			if err != nil {
				logger := logging.GetLogger(org_config_obj, &logging.GUIComponent)
				logger.Error("toolUploadHandler: %v", err)
			}
		})
}

// This is used to upload a file from the GUI:
//  1. From the upload parameter type, the URL will be sent to the
//     client.
//  2. Uploading the artifact pack when inserting into the GUI before
//     merging it.
func formUploadHandler(
	config_obj *config_proto.Config,
	api_client_factory grpc_client.APIClientFactory,
) http.Handler {
	return api_utils.HandlerFunc(nil,
		func(w http.ResponseWriter, r *http.Request) {
			defer utils.CheckForPanic("formUploadHandler")

			org_id := authenticators.GetOrgIdFromRequest(r)
			org_manager, err := services.GetOrgManager()
			if err != nil {
				returnError(config_obj, w, http.StatusUnauthorized, err)
				return
			}

			org_config_obj, err := org_manager.GetOrgConfig(org_id)
			if err != nil {
				returnError(org_config_obj, w, http.StatusUnauthorized, err)
				return
			}

			// Check for acls
			userinfo := GetUserInfo(r.Context(), org_config_obj)
			permissions := acls.COLLECT_CLIENT
			perm, err := services.CheckAccess(org_config_obj, userinfo.Name, permissions)
			if !perm || err != nil {
				returnError(org_config_obj, w, http.StatusUnauthorized, ToolError)
				return
			}

			// Parse our multipart form, 10 << 20 specifies a maximum
			// upload of 10 MB files.
			err = r.ParseMultipartForm(10 << 20)
			if err != nil {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}
			defer func() {
				err := r.MultipartForm.RemoveAll()
				if err != nil {
					logger := logging.GetLogger(org_config_obj, &logging.GUIComponent)
					logger.Error("formUploadHandler MultipartForm.RemoveAll: %v", err)
				}
			}()

			form_desc := &api_proto.FormUploadMetadata{}
			params, pres := r.Form["_params_"]
			if !pres || len(params) != 1 {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}

			err = json.Unmarshal([]byte(params[0]), form_desc)
			if err != nil {
				returnError(org_config_obj, w, http.StatusBadRequest, utils.InvalidArgError)
				return
			}

			// FormFile returns the first file for the given key `file`
			// it also returns the FileHeader so we can get the Filename,
			// the Header and the size of the file
			file, handler, err := r.FormFile("file")
			if err != nil {
				returnError(org_config_obj, w, 403,
					fmt.Errorf("%w: %v", utils.InvalidArgError, err))
				return
			}
			defer file.Close()

			form_desc.Filename = path.Base(handler.Filename)

			path_manager := paths.NewFormUploadPathManager(
				org_config_obj, form_desc.Filename)

			pathspec := path_manager.Path()

			form_desc.VfsPath = pathspec.Components()

			// This is the URL as needed by the client to reach this
			// file. The GUI will embed this in the artifact params
			// for the client to fetch.
			form_desc.Url = path_manager.URL()

			file_store_factory := file_store.GetFileStore(org_config_obj)
			writer, err := file_store_factory.WriteFile(pathspec)
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}
			defer writer.Close()

			err = writer.Truncate()
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}

			_, err = io.Copy(writer, file)
			if err != nil {
				returnError(org_config_obj, w, http.StatusInternalServerError, err)
				return
			}

			serialized, _ := json.Marshal(form_desc)
			_, err = w.Write(serialized)
			if err != nil {
				logger := logging.GetLogger(org_config_obj, &logging.GUIComponent)
				logger.Error("toolUploadHandler: %v", err)
			}
		})
}
