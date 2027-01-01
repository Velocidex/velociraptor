package authenticators

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Velocidex/ordereddict"
	jwt "github.com/golang-jwt/jwt/v4"
	"www.velocidex.com/golang/velociraptor/acls"
	api_proto "www.velocidex.com/golang/velociraptor/api/proto"
	api_utils "www.velocidex.com/golang/velociraptor/api/utils"
	config_proto "www.velocidex.com/golang/velociraptor/config/proto"
	"www.velocidex.com/golang/velociraptor/constants"
	"www.velocidex.com/golang/velociraptor/gui/velociraptor"
	"www.velocidex.com/golang/velociraptor/logging"
	"www.velocidex.com/golang/velociraptor/services"
	utils "www.velocidex.com/golang/velociraptor/utils"
)

var (
	reauthError = errors.New(`Authentication cookie not found, invalid or expired.
You probably need to re-authenticate in a new tab or refresh this page.`)
)

// Middleware function to enforce the request is authenticated.
//  1. Extract the claims from the JWT cookie
//  2. Make sure the user has the required permission on the specified org.
//  3. If user is authorized we pass a token to the gRPC gateway so it
//     can become available inside the API server. This way the HTTP
//     handler can identify the user, and pass that fact to the API
//     backend without needing to re-auth the user again.
func authenticateUserHandle(
	config_obj *config_proto.Config,
	permission acls.ACL_PERMISSION,
	reject_cb func(w http.ResponseWriter, r *http.Request,
		err error, username string),
	parent http.Handler) http.Handler {

	logger := GetLoggingHandler(config_obj)(parent)

	return api_utils.HandlerFunc(parent,
		func(w http.ResponseWriter, r *http.Request) {
			claims, err := getDetailsFromCookie(config_obj, r)
			if err != nil {
				reject_cb(w, r, err, claims.Username)
				return
			}

			username := claims.Username

			// These are not real users ever.
			if utils.IsGatewayUser(config_obj, username) ||
				utils.IsSuperuser(config_obj, username) {
				reject_cb(w, r, utils.PermissionDenied, claims.Username)
				return
			}

			// Now check if the user is allowed to log in.
			users := services.GetUserManager()
			user_record, err := users.GetUser(
				r.Context(), username, username, services.NoOrgs)
			if err != nil {
				reject_cb(w, r, fmt.Errorf("Invalid user: %v", err), username)
				return
			}

			// Does the user have access to the specified org?
			err = CheckOrgAccess(config_obj, r, user_record, permission)
			if err != nil {
				reject_cb(w, r, fmt.Errorf("Insufficient permissions: %v", err), user_record.Name)
				return
			}

			// NOTE: This context is NOT the same context that is received
			// by the API handlers. This context sits on the incoming side
			// of the GRPC gateway. We stuff our data into the
			// GRPC_USER_CONTEXT of the context and the code will convert
			// this value into a GRPC metadata.
			ctx := context.WithValue(
				r.Context(),
				constants.GRPC_USER_CONTEXT,
				utils.Quote(user_record.Name))

			remote_addr := utils.RemoteAddr(r, config_obj.GUI.GetForwardedProxyHeader())

			_ = users.SetUserStats(r.Context(), config_obj, username,
				&api_proto.UserStats{
					LastActiveTime: utils.GetTime().Now().Unix(),
					LastIpAddress:  remote_addr,
				})

			// Need to call logging after auth so it can access
			// the contextKeyUser value in the context.
			logger.ServeHTTP(w, r.WithContext(ctx))
		}).AddChild("GetLoggingHandler")
}

// Reject the user with a message and also add to the audit log.
func reject_with_username(
	config_obj *config_proto.Config,
	w http.ResponseWriter, r *http.Request,
	err error, username, login_url, provider, avatar string) {

	remote_addr := utils.RemoteAddr(r, config_obj.GUI.GetForwardedProxyHeader())

	// Log failed login to the audit log only if there is an actual
	// user. First redirect will have username blank.
	if username != "" {
		err := services.LogAudit(r.Context(),
			config_obj, username, "User rejected by GUI",
			ordereddict.NewDict().
				Set("remote", remote_addr).
				Set("method", r.Method).
				Set("url", r.URL.String()).
				Set("err", err.Error()))
		if err != nil {
			logger := logging.GetLogger(
				config_obj, &logging.FrontendComponent)
			logger.Error("LogAudit: User rejected by GUI %v %v",
				username, remote_addr)
		}

	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusUnauthorized)

	renderRejectionMessage(config_obj,
		r, w, err, username, []velociraptor.AuthenticatorInfo{
			{
				LoginURL:       api_utils.PublicURL(config_obj, login_url),
				ProviderAvatar: avatar,
				ProviderName:   provider,
			},
		})
}

// Extracts the claims from the VelociraptorAuth cookie:
// Ensure the JWT is properly validated and contains all the
// required fields.
func getDetailsFromCookie(
	config_obj *config_proto.Config,
	r *http.Request) (*Claims, error) {

	claims := &Claims{}

	// We store the user name and their details in a local
	// cookie. It is stored as a JWT so we can trust it.
	auth_cookie, err := r.Cookie("VelociraptorAuth")
	if err != nil {
		return claims, reauthError
	}

	// Parse the JWT.
	token, err := jwt.ParseWithClaims(auth_cookie.Value, claims,
		func(token *jwt.Token) (interface{}, error) {
			_, ok := token.Method.(*jwt.SigningMethodHMAC)
			if !ok {
				return claims, errors.New("invalid signing method")
			}
			return []byte(config_obj.Frontend.PrivateKey), nil
		})
	if err != nil {
		return claims, fmt.Errorf("%w: %v", err, reauthError.Error())
	}

	claims, ok := token.Claims.(*Claims)
	if ok && token.Valid {
		return claims, nil
	}

	return claims, reauthError
}
