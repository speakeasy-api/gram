package assets

import (
	"github.com/speakeasy-api/gram/server/design/security"
	"github.com/speakeasy-api/gram/server/design/shared"
	. "goa.design/goa/v3/dsl"
)

var _ = Service("assets", func() {
	Description("Manages assets used by Speakeasy projects.")
	shared.DeclareErrorResponses()

	Security(security.ByKey, security.ProjectSlug, func() {
		Scope("producer")
	})
	Security(security.Session, security.ProjectSlug)

	Method("serveImage", func() {
		Description("Serve an image from Speakeasy.")

		Payload(ServeImageForm)
		Result(ServeImageResult)

		// We remove security for images because they are considered public
		// The rest of these methods will inherit security from the service
		NoSecurity()

		HTTP(func() {
			GET("/rpc/assets.serveImage")
			Param("id")

			Response(StatusOK, func() {
				Header("content_type:Content-Type")
				Header("content_length:Content-Length")
				Header("last_modified:Last-Modified")
				Header("access_control_allow_origin:Access-Control-Allow-Origin")
				Header("cross_origin_resource_policy:Cross-Origin-Resource-Policy")
				Header("content_security_policy:Content-Security-Policy")
				Header("x_content_type_options:X-Content-Type-Options")
			})

			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "serveImage")
		Meta("openapi:extension:x-speakeasy-name-override", "serveImage")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "serveImage"}`)
	})

	Method("uploadImage", func() {

		Description("Upload an image to Speakeasy.")

		Payload(UploadImageForm)

		Result(UploadImageResult)

		HTTP(func() {
			POST("/rpc/assets.uploadImage")
			Header("content_type:Content-Type")
			Header("content_length:Content-Length")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
			SkipRequestBodyEncodeDecode()
		})

		Meta("openapi:operationId", "uploadImage")
		Meta("openapi:extension:x-speakeasy-name-override", "uploadImage")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UploadImage"}`)
	})

	Method("uploadFunctions", func() {
		Description("Upload functions to Speakeasy.")

		Payload(UploadFunctionsForm)

		Result(UploadFunctionsResult)

		HTTP(func() {
			POST("/rpc/assets.uploadFunctions")
			Header("content_type:Content-Type")
			Header("content_length:Content-Length")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
			SkipRequestBodyEncodeDecode()
		})

		Meta("openapi:operationId", "uploadFunctions")
		Meta("openapi:extension:x-speakeasy-name-override", "uploadFunctions")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UploadFunctions"}`)
	})

	Method("uploadOpenAPIv3", func() {
		Description("Upload an OpenAPI v3 document to Speakeasy.")

		Payload(UploadOpenAPIv3Form)

		Result(UploadOpenAPIv3Result)

		HTTP(func() {
			POST("/rpc/assets.uploadOpenAPIv3")
			Header("content_type:Content-Type")
			Header("content_length:Content-Length")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
			SkipRequestBodyEncodeDecode()
		})

		Meta("openapi:operationId", "uploadOpenAPIv3Asset")
		Meta("openapi:extension:x-speakeasy-name-override", "uploadOpenAPIv3")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UploadOpenAPIv3"}`)
	})

	Method("fetchImageFromURL", func() {
		Description("Fetch an image from a URL and upload it to Speakeasy as an image asset.")

		Payload(FetchImageFromURLForm)

		Result(UploadImageResult)

		HTTP(func() {
			POST("/rpc/assets.fetchImageFromURL")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
		})

		Meta("openapi:operationId", "fetchImageFromURL")
		Meta("openapi:extension:x-speakeasy-name-override", "fetchImageFromURL")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "FetchImageFromURL"}`)
	})

	Method("fetchOpenAPIv3FromURL", func() {
		Description("Fetch an OpenAPI v3 document from a URL and upload it to Speakeasy.")

		Payload(FetchOpenAPIv3FromURLForm)

		Result(UploadOpenAPIv3Result)

		HTTP(func() {
			POST("/rpc/assets.fetchOpenAPIv3FromURL")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
		})

		Meta("openapi:operationId", "fetchOpenAPIv3FromURL")
		Meta("openapi:extension:x-speakeasy-name-override", "fetchOpenAPIv3FromURL")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "FetchOpenAPIv3FromURL"}`)
	})

	Method("serveOpenAPIv3", func() {
		Description("Serve an OpenAPIv3 asset from Speakeasy.")

		Payload(ServeOpenAPIv3Form)
		Result(ServeOpenAPIv3Result)

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		HTTP(func() {
			GET("/rpc/assets.serveOpenAPIv3")
			Param("id")
			Param("project_id")

			Response(StatusOK, func() {
				ContentType("*/*")
				Header("content_type:Content-Type")
				Header("content_length:Content-Length")
				Header("last_modified:Last-Modified")
			})

			security.ByKeyHeader()
			security.SessionHeader()
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "serveOpenAPIv3")
		Meta("openapi:extension:x-speakeasy-name-override", "serveOpenAPIv3")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "serveOpenAPIv3"}`)
	})

	Method("serveFunction", func() {
		Description("Serve a Speakeasy Functions asset from Speakeasy.")

		Payload(ServeFunctionForm)
		Result(ServeFunctionResult)

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)

		HTTP(func() {
			GET("/rpc/assets.serveFunction")
			Param("id")
			Param("project_id")

			Response(StatusOK, func() {
				Header("content_type:Content-Type")
				Header("content_length:Content-Length")
				Header("last_modified:Last-Modified")
			})

			security.ByKeyHeader()
			security.SessionHeader()
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "serveFunction")
		Meta("openapi:extension:x-speakeasy-name-override", "serveFunction")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "serveFunction"}`)
	})

	Method("listAssets", func() {
		Description("List all assets for a project.")

		Payload(func() {
			security.SessionPayload()
			security.ProjectPayload()
			security.ByKeyPayload()
		})

		Result(ListAssetsResult)

		HTTP(func() {
			GET("/rpc/assets.list")
			security.SessionHeader()
			security.ProjectHeader()
			security.ByKeyHeader()
		})

		Meta("openapi:operationId", "listAssets")
		Meta("openapi:extension:x-speakeasy-name-override", "listAssets")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "ListAssets"}`)
	})

	Method("uploadChatAttachment", func() {
		Description("Upload a chat attachment to Speakeasy.")

		Security(security.ByKey, security.ProjectSlug, func() {
			Scope("producer")
		})
		Security(security.Session, security.ProjectSlug)
		Security(security.ChatSessionsToken, security.ProjectSlug)

		Payload(UploadChatAttachmentForm)

		Result(UploadChatAttachmentResult)

		HTTP(func() {
			POST("/rpc/assets.uploadChatAttachment")
			Header("content_type:Content-Type")
			Header("content_length:Content-Length")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
			security.ChatSessionsTokenHeader()
			SkipRequestBodyEncodeDecode()
		})

		Meta("openapi:operationId", "uploadChatAttachment")
		Meta("openapi:extension:x-speakeasy-name-override", "uploadChatAttachment")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "UploadChatAttachment"}`)
	})

	Method("serveChatAttachment", func() {
		Description("Serve a chat attachment from Speakeasy.")

		Payload(ServeChatAttachmentForm)
		Result(ServeChatAttachmentResult)

		Security(security.ByKey, func() {
			Scope("producer")
		})
		Security(security.Session)
		Security(security.ChatSessionsToken)

		HTTP(func() {
			GET("/rpc/assets.serveChatAttachment")
			Param("id")
			Param("project_id")

			Response(StatusOK, func() {
				Header("content_type:Content-Type")
				Header("content_length:Content-Length")
				Header("last_modified:Last-Modified")
				Header("content_disposition:Content-Disposition")
				Header("content_security_policy:Content-Security-Policy")
				Header("x_content_type_options:X-Content-Type-Options")
			})

			security.ByKeyHeader()
			security.SessionHeader()
			security.ChatSessionsTokenHeader()
			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "serveChatAttachment")
		Meta("openapi:extension:x-speakeasy-name-override", "serveChatAttachment")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "serveChatAttachment"}`)
	})

	Method("createSignedChatAttachmentURL", func() {
		Description("Create a time-limited signed URL to access a chat attachment without authentication.")

		Security(security.ByKey, security.ProjectSlug, func() {
			Scope("producer")
		})
		Security(security.Session, security.ProjectSlug)
		Security(security.ChatSessionsToken, security.ProjectSlug)

		Payload(CreateSignedChatAttachmentURLForm)
		Result(CreateSignedChatAttachmentURLResult)

		HTTP(func() {
			POST("/rpc/assets.createSignedChatAttachmentURL")
			security.ByKeyHeader()
			security.ProjectHeader()
			security.SessionHeader()
			security.ChatSessionsTokenHeader()
		})

		Meta("openapi:operationId", "createSignedChatAttachmentURL")
		Meta("openapi:extension:x-speakeasy-name-override", "createSignedChatAttachmentURL")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "CreateSignedChatAttachmentURL"}`)
	})

	Method("serveChatAttachmentSigned", func() {
		Description("Serve a chat attachment using a signed URL token.")

		NoSecurity()

		Payload(ServeChatAttachmentSignedForm)
		Result(ServeChatAttachmentSignedResult)

		HTTP(func() {
			GET("/rpc/assets.serveChatAttachmentSigned")
			Param("token")

			Response(StatusOK, func() {
				Header("content_type:Content-Type")
				Header("content_length:Content-Length")
				Header("last_modified:Last-Modified")
				Header("access_control_allow_origin:Access-Control-Allow-Origin")
				Header("content_disposition:Content-Disposition")
				Header("content_security_policy:Content-Security-Policy")
				Header("x_content_type_options:X-Content-Type-Options")
			})

			SkipResponseBodyEncodeDecode()
		})

		Meta("openapi:operationId", "serveChatAttachmentSigned")
		Meta("openapi:extension:x-speakeasy-name-override", "serveChatAttachmentSigned")
		Meta("openapi:extension:x-speakeasy-react-hook", `{"name": "serveChatAttachmentSigned"}`)
	})

})

var ListAssetsResult = Type("ListAssetsResult", func() {
	Required("assets")

	Attribute("assets", ArrayOf(Asset), "The list of assets")
})

var ServeImageForm = Type("ServeImageForm", func() {
	Required("id")
	Attribute("id", String, "The ID of the asset to serve")
})

var ServeImageResult = Type("ServeImageResult", func() {
	Required(
		"content_type",
		"content_length",
		"last_modified",
		"cross_origin_resource_policy",
	)

	Attribute("content_type", String)
	Attribute("content_length", Int64)
	Attribute("last_modified", String)
	Attribute("access_control_allow_origin", String)
	Attribute("cross_origin_resource_policy", String)
	Attribute("content_security_policy", String)
	Attribute("x_content_type_options", String)
})

var UploadOpenAPIv3Form = Type("UploadOpenAPIv3Form", func() {
	Required("content_type", "content_length")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()

	Attribute("content_type", String)
	Attribute("content_length", Int64)
})

var FetchOpenAPIv3FromURLForm = Type("FetchOpenAPIv3FromURLForm", func() {
	Required("url")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()

	Attribute("url", String, "The URL to fetch the OpenAPI document from")
})

var UploadOpenAPIv3Result = Type("UploadOpenAPIv3Result", func() {
	Required("asset")

	Attribute("asset", Asset, "The asset entry that was created in Speakeasy")
})

var FetchImageFromURLForm = Type("FetchImageFromURLForm", func() {
	Required("url")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()

	Attribute("url", String, "The URL to fetch the image from")
})

var UploadImageForm = Type("UploadImageForm", func() {
	Required("content_type", "content_length")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()

	Attribute("content_type", String)
	Attribute("content_length", Int64)
})

var UploadImageResult = Type("UploadImageResult", func() {
	Required("asset")

	Attribute("asset", Asset, "The asset entry that was created in Speakeasy")
})

var UploadFunctionsForm = Type("UploadFunctionsForm", func() {
	Required("content_type", "content_length")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()

	Attribute("content_type", String)
	Attribute("content_length", Int64)
})

var UploadFunctionsResult = Type("UploadFunctionsResult", func() {
	Required("asset")

	Attribute("asset", Asset, "The asset entry that was created in Speakeasy")
})

var ServeOpenAPIv3Form = Type("ServeOpenAPIv3Form", func() {
	Required("id", "project_id")

	security.ByKeyPayload()
	security.SessionPayload()

	Attribute("id", String, "The ID of the asset to serve")
	Attribute("project_id", String, "The procect ID that the asset belongs to")
})

var ServeOpenAPIv3Result = Type("ServeOpenAPIv3Result", func() {
	Required("content_type", "content_length", "last_modified")

	Attribute("content_type", String)
	Attribute("content_length", Int64)
	Attribute("last_modified", String)
})

var ServeFunctionForm = Type("ServeFunctionForm", func() {
	Required("id", "project_id")

	security.ByKeyPayload()
	security.SessionPayload()

	Attribute("id", String, "The ID of the asset to serve")
	Attribute("project_id", String, "The procect ID that the asset belongs to")
})

var ServeFunctionResult = Type("ServeFunctionResult", func() {
	Required("content_type", "content_length", "last_modified")

	Attribute("content_type", String)
	Attribute("content_length", Int64)
	Attribute("last_modified", String)
})

var Asset = Type("Asset", func() {
	Required("id", "kind", "sha256", "content_type", "content_length", "created_at", "updated_at")

	Attribute("id", String, "The ID of the asset")
	Attribute("kind", String, func() {
		Enum("openapiv3", "image", "functions", "chat_attachment", "unknown")
	})
	Attribute("sha256", String, "The SHA256 hash of the asset, or empty when none is stored. New chat attachments store none; older ones may still return a digest.")
	Attribute("content_type", String, "The content type of the asset")
	Attribute("content_length", Int64, "The content length of the asset")
	Attribute("created_at", String, func() {
		Description("The creation date of the asset.")
		Format(FormatDateTime)
	})
	Attribute("updated_at", String, func() {
		Description("The last update date of the asset.")
		Format(FormatDateTime)
	})
})

var UploadChatAttachmentForm = Type("UploadChatAttachmentForm", func() {
	Required("content_type", "content_length")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()
	security.ChatSessionsTokenPayload()

	Attribute("content_type", String)
	Attribute("content_length", Int64)
})

var UploadChatAttachmentResult = Type("UploadChatAttachmentResult", func() {
	Required("asset", "url")

	Attribute("asset", Asset, "The asset entry that was created in Speakeasy")
	Attribute("url", String, "The URL to serve the chat attachment")
})

var ServeChatAttachmentForm = Type("ServeChatAttachmentForm", func() {
	Required("id", "project_id")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ChatSessionsTokenPayload()

	Attribute("id", String, "The ID of the attachment to serve")
	Attribute("project_id", String, "The project ID that the attachment belongs to")
})

var ServeChatAttachmentResult = Type("ServeChatAttachmentResult", func() {
	Required("content_type", "content_length", "last_modified", "content_disposition", "content_security_policy", "x_content_type_options")

	Attribute("content_type", String)
	Attribute("content_length", Int64)
	Attribute("last_modified", String)
	Attribute("content_disposition", String)
	Attribute("content_security_policy", String)
	Attribute("x_content_type_options", String)
})

var CreateSignedChatAttachmentURLForm = Type("CreateSignedChatAttachmentURLForm", func() {
	Required("id", "project_id")
	security.ByKeyPayload()
	security.SessionPayload()
	security.ProjectPayload()
	security.ChatSessionsTokenPayload()

	Attribute("id", String, "The ID of the chat attachment")
	Attribute("project_id", String, "The project ID that the attachment belongs to")
	Attribute("ttl_seconds", Int, "Time-to-live in seconds (default: 600, max: 3600)")
})

var CreateSignedChatAttachmentURLResult = Type("CreateSignedChatAttachmentURLResult", func() {
	Required("url", "expires_at")

	Attribute("url", String, "The signed URL to access the chat attachment")
	Attribute("expires_at", String, func() {
		Description("When the signed URL expires")
		Format(FormatDateTime)
	})
})

var ServeChatAttachmentSignedForm = Type("ServeChatAttachmentSignedForm", func() {
	Required("token")

	Attribute("token", String, "The signed JWT token")
})

var ServeChatAttachmentSignedResult = Type("ServeChatAttachmentSignedResult", func() {
	Required("content_type", "content_length", "last_modified", "content_disposition", "content_security_policy", "x_content_type_options")

	Attribute("content_type", String)
	Attribute("content_length", Int64)
	Attribute("last_modified", String)
	Attribute("access_control_allow_origin", String)
	Attribute("content_disposition", String)
	Attribute("content_security_policy", String)
	Attribute("x_content_type_options", String)
})
